package agent

import (
	"encoding/json"
	"io"

	"github.com/zalkilabs/zalki/internal/model"
)

type HookInput struct {
	// Set only by core from the adapter's Lifecycle (PromptMayRegister for a
	// prompt hook, ActivityMayRegister for an Activity hook); JSON cannot select creation.
	AllowRegistration bool `json:"-"`
	// Registered is true when this very hook created the session (a prompt or
	// Activity hook of a chat core had not seen). The new session has credentials
	// nobody holds yet. Set only by core; JSON cannot set it.
	Registered bool `json:"-"`
	// StartOnPrompt is true when core asks the adapter whether a prompt hook is also the start of its
	// chat (see Lifecycle.StartsOnPrompt): Event then reads SessionStart. The call comes at a prompt, not
	// at the client's start, so the adapter has no reason to wait for the client's list. Set only by
	// core; JSON cannot set it.
	StartOnPrompt bool   `json:"-"`
	SessionID     string `json:"session_id"`
	CWD           string `json:"cwd"`
	Event         string `json:"hook_event_name"`
	// NativeEvent is the event name the client sent, before core mapped it to
	// Event. Set only by core, and again after NormalizeHook; JSON cannot set it.
	// An adapter reads it to tell native events apart that map to one common
	// Event. Core never decides from it.
	NativeEvent string `json:"-"`
	Source      string `json:"source"`
	// ToolUseID is the id the client gave to the tool call a PreToolUse hook is
	// about. Core only uses it to record which session makes that call.
	ToolUseID string `json:"tool_use_id"`
	// ToolName is the name the client gave to that tool.
	ToolName string `json:"tool_name"`
	// AgentID is set by a client when the hook runs inside a subagent of the
	// chat, and empty in the main chat. Claude Code and Codex both name it
	// agent_id.
	AgentID string `json:"agent_id"`
	// Native is a JSON object with the client-specific hook fields the adapter
	// declared in its descriptor (AdapterDescriptor.Native), and only those.
	// Core checks their types and keeps nothing else. Only the adapter's
	// NormalizeHook and HandleHook interpret it; core decides from the
	// canonical Event.
	Native       json.RawMessage `json:"-"`
	Prompt       string          `json:"prompt"`
	SessionTitle *string         `json:"session_title"`
	// LastAssistantMessage is optional turn text from a Stop hook. Only a short
	// single line is forwarded, and only when a completion watch is waiting.
	LastAssistantMessage string `json:"last_assistant_message,omitempty"`
}

type StartupContext struct {
	Actor, Capability, StateDir, ConfigFile, Instructions string
	// Executable is captured before core takes the journal lock for pure rendering.
	Executable string
}

// HookRegistration is what an adapter reports when a lifecycle hook registers a session.
type HookRegistration struct {
	Endpoint *model.Endpoint
	// PreserveGeneration keeps the registration of an existing chat: its
	// generation, held and unread messages. Core never keeps a retired chat.
	PreserveGeneration bool
	// KeepCredential, with PreserveGeneration, keeps the chat's credential and adapter state as well
	// as its registration when the chat is registered and not retired. A start then changes nothing
	// of the chat's identity, whoever sends it: the credential of such a chat is claimed later (and
	// once), not handed out at the start. Without it a kept registration still gets a fresh credential.
	KeepCredential bool
	// PreserveUnlessLive keeps it as well, but only when the earlier process of
	// the chat is not known to be running (a resume, or a start of a known chat).
	// A chat whose liveness is unknown counts as not running.
	PreserveUnlessLive bool
	// Owner is the process of the chat, for an adapter that reads it from the client's own record
	// instead of from the hook's parent processes. Core records it only after it has checked that
	// the process exists, belongs to this user and has this start fingerprint; an owner that fails
	// the check is treated as no owner. A nil Owner leaves the owner to core's usual lookup.
	Owner *model.ProcessRef
}

// HookAdapter normalizes lifecycle hooks and supplies client startup output.
type HookAdapter interface {
	NormalizeHook(HookInput) (HookInput, error)
	RegisterHook(HookInput) (HookRegistration, error)
	HandleHook(HookHost, HookInput, string, io.Writer) (bool, error)
	StartupOutput(StartupContext) (any, error)
}

// ForeignClientAdapter optionally lets an adapter refuse a hook call that does not
// look like it came from the adapter's own client, for example another program that
// runs this client's hook settings. It is a claim check, not an identity proof: it
// only tells "this is not what the client sends". ForeignClient names the checks
// the call failed, each a short word of a fixed set core logs (see bus); an empty
// result means the call looks like the client's own. decoded is false when core
// could not decode the hook input; then the adapter judges only from what it can
// see without the input, and must not call a call foreign for a field it could not
// read. Core ends a refused call with success: no output, no lookup, no write.
type ForeignClientAdapter interface {
	ForeignClient(event HookInput, decoded bool) []string
}

// CallClaimerAdapter optionally lets an adapter say that a hook call belongs to its own client although
// the call came to another adapter's hook command: one client can run the hook settings of another.
// ClaimsCall judges the call as ForeignClient does, from the environment and the decoded input, and
// returns true only for a call that carries this client's own marks. Core then ends the call at the
// other adapter as a refusal, before that adapter registers or fails anything. A claim never accepts
// a call for the claiming adapter: the client's own hook command is what registers it.
// The input was decoded as the other adapter's client sends it, so only its common fields can be used.
type CallClaimerAdapter interface {
	ClaimsCall(event HookInput) bool
}

// HookPayloadAdapter optionally opts one native event into the bounded streaming
// selector. Core validates a complete object, discards only the top-level
// tool_input/tool_response values, and caps wire input at 32 MiB and retained
// metadata at 8 MiB. Other events keep 8 MiB admission; an empty event opts out.
// The policy comes from the trusted adapter, never the incoming JSON.
type HookPayloadAdapter interface {
	ExtendedHookEvent() string
}

// HookHost exposes bounded lifecycle operations, never the service, registry,
// transport override, or arbitrary journal read/write access. Core's host
// requires a nonempty bound actor and an identical supplied id for each
// operation, rejecting mismatches before Store calls or prompt parsing.
// Adapters that own client state may additionally use LifecycleHost, not
// arbitrary credential reads or rotation.
type HookHost interface {
	UpdateSession(string, model.SessionState, bool) error
	EmitPending(string) (string, error)
	CompletedNativePrompt(string, string) (string, error)
}

// StandardHooks supplies default lifecycle behavior for adapters that need none of their own.
// It has no StartupOutput: what a client reads at session start is that client's own format,
// so every hook adapter writes its own.
type StandardHooks struct{}

func (StandardHooks) NormalizeHook(event HookInput) (HookInput, error) { return event, nil }
func (StandardHooks) RegisterHook(HookInput) (HookRegistration, error) {
	return HookRegistration{}, nil
}
func (StandardHooks) HandleHook(HookHost, HookInput, string, io.Writer) (bool, error) {
	return false, nil
}

// StandardEvents lists the common lifecycle events adapters may map native hook names onto.
func StandardEvents(interrupt bool) map[string]string {
	events := map[string]string{}
	for _, event := range []string{"SessionStart", "SessionEnd", "PermissionRequest", "PostToolUse", "UserPromptSubmit", "Stop"} {
		events[event] = event
	}
	if interrupt {
		events["Interrupt"] = "Interrupt"
	}
	return events
}
