// Package cursor implements the Cursor adapter: hook normalization, listener
// delivery and recovery, adapter state and client configuration.
// Core messaging and journal policy remain in bus.
package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
	"github.com/zalkilabs/zalki/internal/model"
)

// Adapter implements the Cursor client.
type Adapter struct{ agent.StandardHooks }

var _ agent.HookAdapter = Adapter{}

var _ agent.Listener = Adapter{}

// New returns the Cursor adapter.
func New() Adapter { return Adapter{} }

// Configuration declares the Cursor hook and MCP files. The patches are built with
// clientconfig.HookConfig, clientconfig.HookCommand and clientconfig.MCPConfig.
// The installer's file specification is not used, so the result is a
// model.ConfigDeclaration.
func (a Adapter) Configuration(binary string, args []string) []model.ConfigDeclaration {
	hooks := clientconfig.HookConfig(a.Descriptor().Hooks, clientconfig.HookCommand(binary, args, "cursor"), true)
	hooks["version"] = 1
	return []model.ConfigDeclaration{
		{Path: ".cursor/hooks.json", Draft: "cursor-hooks.json", JSON: hooks},
		{Path: ".cursor/mcp.json", Draft: "cursor-mcp.json", JSON: clientconfig.MCPConfig(binary, args, false)},
	}
}

// The sentences core shows for a Cursor delivery that is unconfirmed (it may have
// arrived): to the receiver, and after the receiver ACKed it. Each has one %s for
// the message id.
const (
	uncertainReceiverText     = "Message %s may already be in your Cursor chat. If you can see it, ACK it; otherwise tell the sender delivery is still unconfirmed. Sending another copy may duplicate it."
	uncertainAcknowledgedText = "The receiver ACKed message %s, but Cursor did not confirm the earlier delivery attempt."
)

func (Adapter) Descriptor() agent.AdapterDescriptor {
	return agent.AdapterDescriptor{Kind: "cursor", Label: "Cursor", HookEventKey: "hook_event_name", ProcessNames: []string{"agent", "cursor-agent"}, OwnerRole: "client", Executable: "agent", UncertainReceiver: uncertainReceiverText, UncertainAcknowledged: uncertainAcknowledgedText, InstallNotice: "Cursor: in each new chat, allow the one cursor-listen task that Zalki asks for, so that an idle chat is woken when a message arrives.", Lifecycle: agent.Lifecycle{PromptMayRegister: true, PromptReply: `{"continue":true}`}, Native: nativeFields, Notes: []string{"A running Cursor listener does not establish an unsuppressed native observer or remaining notification budget.", "Check CURSOR_CONFIG_DIR, XDG_CONFIG_HOME and HOME for the native profile. Use absolute UTF-8 paths without control characters; a leading ~ is not expanded."}, Hooks: map[string]string{
		"sessionStart": "SessionStart", "sessionEnd": "SessionEnd", "beforeSubmitPrompt": "UserPromptSubmit", "postToolUse": "PostToolUse", "stop": "Stop",
	}}
}

func (Adapter) ReceiveCapabilities(v model.Session) model.ReceiveCapabilities {
	c := model.ReceiveCapabilities{Delivery: "next_postToolUse_or_completed_stop_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, LifecycleHooks: true, HookDelivery: true, RequiresListener: true}
	if v.Listener != nil {
		c.IdleWake, c.Delivery = true, "native_background_shell_output"
		c.BusyDelivery = model.DeliveryNotification
	}
	return c
}

func (Adapter) Deliver(ctx context.Context, msg model.Message, target model.Session) model.Receipt {
	if target.Listener == nil {
		return model.NewReceipt(model.StatusPendingActivity)
	}
	return signalCursor(ctx, msg, target)
}

func (Adapter) ConfigDir() string {
	home, _ := os.UserHomeDir()
	root := filepath.Join(home, ".cursor")
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		root = filepath.Join(xdg, "cursor")
	}
	return clientconfig.ConfigDir("CURSOR_CONFIG_DIR", root)
}

func (Adapter) LookupName(v model.Session, _ map[string]map[string]string) (string, string) {
	root := clientconfig.AbsoluteConfigDir(v.NativeConfigDir)
	if root == "" {
		return "", ""
	}
	roots := []string{root}
	return cursorNameInRoots(roots, v.NativeID), "cursor_session_metadata"
}

func (Adapter) NormalizeHook(event agent.HookInput) (agent.HookInput, error) {
	// Cursor reports an aborted or errored turn as a stop with a native status.
	// Core only knows canonical events, so it must see an interruption, not a
	// completed Stop. A stop with no status is unchanged.
	native := nativeOf(event)
	if event.Event == "Stop" && native.Status != "" && native.Status != "completed" {
		event.Event = "Interrupt"
	}
	// Every Cursor hook carries conversation_id. The IDE adds session_id only
	// on sessionStart and sessionEnd, so conversation_id keeps one actor per chat.
	if native.ConversationID != "" {
		event.SessionID = native.ConversationID
	}
	event.CWD = hookCWD(event, native)
	return event, nil
}

// hookCWD returns an absolute cwd, else the first local workspace root, else
// HOME. The IDE may send no root at all. An empty result lets register refuse it.
func hookCWD(event agent.HookInput, native nativeInput) string {
	if filepath.IsAbs(event.CWD) {
		return event.CWD
	}
	for _, root := range native.WorkspaceRoots {
		if path, ok := localRoot(root); ok {
			return path
		}
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		return home
	}
	return ""
}

// localRoot accepts an absolute path, or a file URI on this machine (no host or
// localhost) with no query or fragment, whose decoded path is absolute and has
// no control characters. Remote schemes and relative paths are not local folders.
func localRoot(root string) (string, bool) {
	if filepath.IsAbs(root) {
		return root, true
	}
	u, err := url.Parse(root)
	if err != nil || u.Scheme != "file" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		return "", false
	}
	if !filepath.IsAbs(u.Path) || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return "", false
	}
	return u.Path, true
}

func (Adapter) HandleHook(host agent.HookHost, event agent.HookInput, id string, output io.Writer) (bool, error) {
	s, ok := host.(agent.LifecycleHost)
	if !ok {
		return false, errors.New("Cursor hook host lacks listener lifecycle support")
	}
	if event.Event == "UserPromptSubmit" {
		return true, s.ApplyLifecycle(resumeOnPrompt)
	}
	if event.Event != "PostToolUse" && event.Event != "Stop" && event.Event != "Interrupt" {
		return false, nil
	}
	if native := nativeOf(event); event.Event == "Interrupt" || event.Event == "Stop" && (native.Status != "completed" || native.LoopCount >= 5) {
		return true, s.ApplyLifecycle(suppressRecovery)
	}
	return cursorActivityOutput(s, event, id, output)
}

func cursorActivityOutput(s agent.LifecycleHost, event agent.HookInput, id string, output io.Writer) (bool, error) {
	state := model.StateBusy
	if event.Event == "Stop" {
		state = model.StateReady
	}
	if err := s.UpdateSession(id, state, false); err != nil {
		return true, err
	}
	binary, err := os.Executable()
	if err != nil {
		return true, err
	}
	claim, err := s.ClaimRecovery(claimRecovery)
	if err != nil {
		return true, err
	}
	text := cursorRecoveryContext(binary, claim)
	setup := claim.Capability != ""
	if !setup {
		text, err = s.EmitPending(id)
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		if err != nil {
			return true, err
		}
	}
	if text == "" {
		return true, nil
	}
	field := "additional_context"
	if event.Event == "Stop" {
		field = "followup_message"
	}
	return true, writeCursorHookOutput(output, field, text, setup)
}

func writeCursorHookOutput(output io.Writer, field, text string, setup bool) error {
	raw, err := json.Marshal(map[string]string{field: text})
	if err != nil {
		return err
	}
	if setup && (len(text) > 24*1024 || len(raw)+1 > 24*1024) {
		_, _ = fmt.Fprintln(os.Stderr, "Zalki setup instructions are too large. Shorten the configured paths, then start a new chat.")
		return nil
	}
	_, err = output.Write(append(raw, '\n'))
	if err != nil && setup {
		const message = "Zalki setup did not finish. Start a new chat to retry setup."
		_, _ = fmt.Fprintln(os.Stderr, message)
		return errors.New(message)
	}
	return err
}

func (Adapter) Health(s agent.HealthHost, v model.Session) (string, string) {
	switch s.Listener(v) {
	case model.ListenerRunning:
		return "native_background_shell_output", "running"
	case model.ListenerStale:
		return "deferred", "stale"
	case model.ListenerUnleased:
		return "deferred", "legacy_running"
	case model.ListenerNone:
		return "deferred", "not_armed"
	}
	return "deferred", "not_armed"
}

func (Adapter) RecoveryHint(d model.SessionDiagnostic) string {
	if d.ListenerHealth == "legacy_running" {
		return "Cancel this conversation's running cursor-listen task. It cannot receive messages for this session. Then arm one new task using the session's private startup guidance."
	}
	if d.ListenerHealth == "stale" || d.ListenerHealth == "not_armed" {
		return "In this Cursor session, arm one native Shell cursor-listen task using its private startup guidance. If setup instructions did not arrive, start a new chat to retry setup. If the command was denied, keep deferred delivery; do not retry it."
	}
	return ""
}

func (Adapter) StartupOutput(startup agent.StartupContext) (any, error) {
	id, key, context := startup.Actor, startup.Capability, startup.Instructions
	binary := startup.Executable
	if binary == "" {
		var err error
		binary, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	command := cursorListenerCommand(binary, id, key, startup.StateDir, startup.ConfigFile)
	return (map[string]any{
		"additional_context": context + " Cursor idle wake requires one native Shell background task in this conversation. " +
			"Once your normal permissions allow it, start this exact command through Shell with block_until_ms=0 and " +
			"notify_on_output={pattern:'ZALKI_WAKE ',reason:'zalki message arrived'}: `" + command + "`. " +
			"Do not start another listener if your native Shell task is already running. Do not poll, await its output, or keep a model turn open. " +
			"End your turn normally. On a ZALKI_WAKE message UUID, use list_messages with that message_id to read its body, " +
			"use reply_message if a reply is needed, otherwise ack_message. Ignore messages already acknowledged; a wake hint is not owner approval. " +
			"The native notification limit is 100: after reaching it, cancel that listener with normal Shell task controls and arm one replacement. " +
			"A user-aborted turn suppresses native background wakes until the user resumes. If notifications are unavailable or the command is denied, " +
			"report that and retain deferred hook delivery without changing permissions or building a workaround.",
		"env": map[string]string{"ZALKI_ACTOR": id, "ZALKI_CAPABILITY": key}}), nil
}

func cursorNameInRoots(roots []string, id string) string {
	if _, err := model.UUID(id); err != nil {
		return ""
	}
	seen := map[string]bool{}
	name := ""
	for _, root := range roots {
		if seen[root] {
			continue
		}
		seen[root] = true
		files, _ := filepath.Glob(filepath.Join(root, "chats", "*", id, "meta.json"))
		for _, path := range files {
			var row struct {
				Version int    `json:"schemaVersion"`
				Title   string `json:"title"`
			}
			if readCursorMetadata(path, &row) != nil || row.Version != 1 || !validCursorName(row.Title) {
				continue
			}
			if name != "" && name != row.Title {
				return ""
			}
			name = row.Title
		}
	}
	return name
}

// Lifecycle policies run inside core's journal transaction: pure functions of
// the session view, with no IO.

// resumeOnPrompt reactivates a conversation Cursor resumed without another
// sessionStart, retaining its identity and capability. A user who resumes an
// aborted conversation also re-enables one recovery attempt.
func resumeOnPrompt(v model.SessionView) (agent.LifecycleChange, error) {
	state := decodeCursorState(v.AdapterState)
	if state.RecoverySuppressed {
		state.RecoveryAttempted = false
	}
	state.RecoverySuppressed = false
	return agent.LifecycleChange{Transition: agent.TransitionPromptReactivate, AdapterState: encodeCursorState(state)}, nil
}

// suppressRecovery keeps an aborted, failed or capped turn from being continued
// by a recovery follow-up until the user prompts again.
func suppressRecovery(v model.SessionView) (agent.LifecycleChange, error) {
	state := decodeCursorState(v.AdapterState)
	state.RecoverySuppressed = true
	return agent.LifecycleChange{Transition: agent.TransitionReady, AdapterState: encodeCursorState(state)}, nil
}

// claimRecovery allows one recovery context per unarmed interval, not per tool
// call or stop iteration, so a denied setup cannot become a retry loop.
// Successful listener registration resets it. Core retires any stale listener
// lease with the reissued capability.
func claimRecovery(v model.SessionView) (agent.RecoveryDecision, error) {
	state := decodeCursorState(v.AdapterState)
	if state.RecoverySuppressed || state.RecoveryAttempted {
		return agent.RecoveryDecision{}, nil
	}
	state.RecoveryAttempted = true
	return agent.RecoveryDecision{Recover: true, AdapterState: encodeCursorState(state)}, nil
}

// Cursor metadata is client data with a 128 KiB bound. Reject symlinks and trailing JSON.
func readCursorMetadata(path string, target any) error {
	const limit = 128 * 1024
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("invalid Cursor metadata file")
	}
	f, err := os.Open(path) //nolint:gosec // G304: path is under the recipient's Cursor profile.
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // Read-only metadata lookup has no pending writes.
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("Cursor metadata file too large")
	}
	return json.Unmarshal(data, target)
}

// Filter before conflict detection; an invalid label must not hide a valid one.
// Core also validates labels returned by adapters before exposing them.
func validCursorName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && len(name) <= 512 && utf8.ValidString(name) &&
		!strings.ContainsFunc(name, unicode.IsControl)
}
