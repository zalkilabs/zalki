// Package claude implements the Claude Code adapter: hook normalization,
// messaging-socket delivery, client configuration and session liveness evidence.
// Core messaging and journal policy remain in bus.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/adapters/internal/socketio"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
	"github.com/zalkilabs/zalki/internal/model"
)

// Adapter implements the Claude client.
type Adapter struct{ agent.StandardHooks }

var _ agent.HookAdapter = Adapter{}
var _ agent.ForeignClientAdapter = Adapter{}

// New returns the Claude adapter.
func New() Adapter { return Adapter{} }

// StartupOutput renders the startup instructions in the format Claude reads:
// one hookSpecificOutput object. It is this adapter's own; core has no default.
func (Adapter) StartupOutput(startup agent.StartupContext) (any, error) {
	return map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": "SessionStart", "additionalContext": startup.Instructions}}, nil
}

// Configuration declares the Claude hook and MCP files. The patches are built with
// clientconfig.HookConfig, clientconfig.HookCommand and clientconfig.MCPConfig.
// The installer's file specification is not used, so the result is a
// model.ConfigDeclaration.
func (a Adapter) Configuration(binary string, args []string) []model.ConfigDeclaration {
	return []model.ConfigDeclaration{
		{Path: ".claude/settings.json", ConfigRootEnv: "CLAUDE_CONFIG_DIR", Draft: "claude-hooks.json", JSON: clientconfig.HookConfig(a.Descriptor().Hooks, clientconfig.HookCommand(binary, args, "claude"), false)},
		{Path: ".claude.json", ConfigRootEnv: "CLAUDE_CONFIG_DIR", Draft: "claude-mcp.json", JSON: clientconfig.MCPConfig(binary, args, true)},
	}
}

// The sentences core shows for a Claude delivery that is unconfirmed (it may have
// arrived): to the receiver, and after the receiver ACKed it. Each has one %s for
// the message id.
const (
	uncertainReceiverText     = "Message %s may already be in your Claude session. If you can see it, ACK it; otherwise tell the sender delivery is still unconfirmed. Sending another copy may duplicate it."
	uncertainAcknowledgedText = "The receiver ACKed message %s, but Claude did not confirm the earlier delivery attempt."
)

// claudeNativeFields are the Claude hook keys core keeps in HookInput.Native: the transcript path, which
// every Claude Code hook call carries and ForeignClient checks. Nothing is recorded of it.
var claudeNativeFields = []agent.NativeField{{Key: "transcript_path", Kind: agent.NativeString, Capture: agent.CaptureNone}}

// identityEnv are the variables Claude Code puts in the environment of its hook calls. A real call has
// at least one of them (the messaging socket is gone at session end, so it cannot be the only one).
var identityEnv = []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"}

// ForeignClient says what makes a hook call not look like Claude Code: "env" when none of
// the identity variables is set, and "transcript_path" when the input has no transcript
// path. It is a claim check, not an identity proof: a client started inside a Claude shell
// inherits the variables, so the transcript path decides, and a client that fakes both is
// stopped later by the session id check in RegisterHook. When the input could not be
// decoded, only the environment is judged.
func (Adapter) ForeignClient(event agent.HookInput, decoded bool) []string {
	var failed []string
	if !slices.ContainsFunc(identityEnv, func(name string) bool { return os.Getenv(name) != "" }) {
		failed = append(failed, "env")
	}
	if decoded && transcriptPath(event) == "" {
		failed = append(failed, "transcript_path")
	}
	return failed
}

func transcriptPath(event agent.HookInput) string {
	var native struct {
		TranscriptPath string `json:"transcript_path"`
	}
	if len(event.Native) == 0 || json.Unmarshal(event.Native, &native) != nil {
		return ""
	}
	return native.TranscriptPath
}

func (Adapter) Descriptor() agent.AdapterDescriptor {
	return agent.AdapterDescriptor{Kind: "claude", Label: "Claude", HookEventKey: "hook_event_name", Native: claudeNativeFields, Hooks: hookEvents(), ProcessNames: []string{"claude"}, OwnerRole: "client", Executable: "claude", UncertainReceiver: uncertainReceiverText, UncertainAcknowledged: uncertainAcknowledgedText, Notes: []string{"Check CLAUDE_CONFIG_DIR and HOME for the native profile. Use absolute UTF-8 paths without control characters; a leading ~ is not expanded."}}
}

// hookEvents are the native hook names Zalki installs for Claude: the standard
// lifecycle events, PreToolUse, which records each Zalki tool call, and
// StopFailure. A turn that ends with an API error sends StopFailure and no Stop,
// so StopFailure is the common event Interrupt: the chat is ready again.
func hookEvents() map[string]string {
	events := agent.StandardEvents(false)
	events[agent.PreToolUse] = agent.PreToolUse
	events["StopFailure"] = "Interrupt"
	return events
}

// CallSource says where Claude names a tool call: _meta["claudecode/toolUseId"]
// is the id its PreToolUse hook sees as tool_use_id. Claude gives the call no
// session id, so the record of the hook alone names the chat. The hook runs
// before a permission prompt that the user may answer slowly, so a record
// lives 15 minutes.
func (Adapter) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "claudecode/toolUseId", RecordTTL: 15 * time.Minute, MissingRecordHint: "Zalki tools work in Claude Code only when the session loaded the zalki hooks: restart this session after zalki upgrade, then call the tool again"}
}

func (Adapter) ReceiveCapabilities(model.Session) model.ReceiveCapabilities {
	return model.ReceiveCapabilities{IdleWake: true, Delivery: "local_socket", Inbox: model.InboxNative, BusyDelivery: model.DeliveryBetweenTools, LifecycleHooks: true, RequiresEndpoint: true}
}

func (Adapter) Deliver(ctx context.Context, msg model.Message, target model.Session) model.Receipt {
	return writeClaude(ctx, msg, target)
}

func (Adapter) ConfigDir() string {
	home, _ := os.UserHomeDir()
	return clientconfig.ConfigDir("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
}

func (Adapter) LookupName(v model.Session, indexes map[string]map[string]string) (string, string) {
	root := clientconfig.AbsoluteConfigDir(v.NativeConfigDir)
	if root == "" {
		return "", ""
	}
	index := "claude:" + root
	if _, ok := indexes[index]; !ok {
		indexes[index] = claudeNames(root)
	}
	return indexes[index][v.NativeID], "claude_session_metadata"
}

func (Adapter) RegisterHook(event agent.HookInput) (agent.HookRegistration, error) {
	value := os.Getenv("CLAUDE_CODE_SESSION_ID")
	if value != "" && !strings.EqualFold(value, event.SessionID) {
		return agent.HookRegistration{}, errors.New("hook session/environment identity mismatch")
	}
	// A call that carries the messaging socket says it is Claude Code. Its session id variable must
	// then be there and equal to the input; otherwise another process could register as this client
	// with a socket it inherited. This is an error to be seen, not a quiet refusal.
	if value == "" && os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET") != "" {
		return agent.HookRegistration{}, errors.New("hook session/environment identity missing")
	}
	endpoint, err := agent.InspectEndpoint(os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET"))
	registration := agent.HookRegistration{Endpoint: endpoint}
	switch event.Source {
	case "compact":
		// The same conversation in the same process: keep the registration, with
		// its held and pending messages.
		registration.PreserveGeneration = true
	case "", "startup", "resume":
		// The same chat in a new process: keep its registration once the earlier
		// process is gone. While it still runs, this is a second incarnation.
		registration.PreserveUnlessLive = true
	}
	return registration, err
}

func (Adapter) Health(_ agent.HealthHost, v model.Session) (string, string) {
	if agent.CheckEndpoint(v.Endpoint) == nil {
		return "bound_socket_present", ""
	}
	return "socket_unavailable", ""
}

func (Adapter) RecoveryHint(d model.SessionDiagnostic) string {
	if d.TransportHealth == "socket_unavailable" {
		return "Restart Claude so its default integration can register a fresh messaging socket."
	}
	return ""
}

func writeClaude(ctx context.Context, msg model.Message, target model.Session) model.Receipt {
	if err := agent.CheckEndpoint(target.Endpoint); err != nil {
		return failedReceipt(model.StatusNotSent, err)
	}
	// This undocumented wire format may change between client versions.
	frame := map[string]any{"msgV": 1, "msg_id": msg.ID, "type": "user",
		"message": map[string]string{"role": "user", "content": model.Envelope(msg)}, "priority": "next"}
	encoded, err := json.Marshal(frame)
	if err != nil {
		return failedReceipt(model.StatusNotSent, err)
	}
	encoded = append(encoded, '\n')
	if len(encoded) > 65536 {
		receipt := model.NewReceipt(model.StatusNotSent)
		receipt.Error = "Claude frame too large"
		return receipt
	}
	dialer := net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "unix", target.Endpoint.Path)
	if err != nil {
		return failedReceipt(model.StatusNotSent, err)
	}
	defer conn.Close() //nolint:errcheck // Delivery reports write errors before connection cleanup.
	if err := agent.CheckEndpoint(target.Endpoint); err != nil {
		return failedReceipt(model.StatusNotSent, err)
	}
	return writeClaudeFrame(ctx, conn, encoded)
}

func writeClaudeFrame(ctx context.Context, conn net.Conn, encoded []byte) model.Receipt {
	release, err := socketio.BindContext(ctx, conn, 5*time.Second)
	if err != nil {
		return failedReceipt(model.StatusNotSent, err)
	}
	defer release()
	status := model.StatusNotSent
	for len(encoded) > 0 {
		if err := ctx.Err(); err != nil {
			return failedReceipt(status, err)
		}
		// Once Write is attempted, cancellation cannot prove safe non-delivery.
		status = model.StatusUnknownWrite
		n, err := conn.Write(encoded)
		if err != nil || n == 0 {
			if err == nil {
				err = errors.New("zero byte write")
			}
			return failedReceipt(model.StatusUnknownWrite, err)
		}
		encoded = encoded[n:]
	}
	// Claude 2.1.316 sends no inline ACK, even for silently ignored frames.
	// EOF is not acceptance.
	return model.NewReceipt(model.StatusTransportWritten)
}

func claudeNames(root string) map[string]string {
	names := map[string]string{}
	conflicts := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(root, "sessions", "*.json"))
	for _, path := range files {
		var row struct {
			ID   string `json:"sessionId"`
			Name string `json:"name"`
		}
		if readClaudeMetadata(path, &row) != nil || !validClaudeName(row.Name) {
			continue
		}
		if previous, ok := names[row.ID]; ok && previous != row.Name {
			conflicts[row.ID] = true
		}
		names[row.ID] = row.Name
	}
	for id := range conflicts {
		delete(names, id)
	}
	return names
}

// Claude metadata is client data with a 128 KiB bound. Reject symlinks and trailing JSON.
func readClaudeMetadata(path string, target any) error {
	const limit = 128 * 1024
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("invalid Claude metadata file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: path is under the recipient's Claude profile.
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // Read-only metadata lookup has no pending writes.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("Claude metadata file too large")
	}
	return json.Unmarshal(data, target)
}

// Filter before conflict detection; an invalid label must not hide a valid one.
// Core also validates labels returned by adapters before exposing them.
func validClaudeName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && len(name) <= 512 && utf8.ValidString(name) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}

func failedReceipt(status model.DeliveryStatus, err error) model.Receipt {
	receipt := model.NewReceipt(status)
	receipt.Error = err.Error()
	return receipt.WithCause(err)
}
