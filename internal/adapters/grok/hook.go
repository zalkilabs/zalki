package grok

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/termtext"
)

// permitTTL is how long the user's typed connect command lets the chat claim a key again.
const permitTTL = 5 * time.Minute

// now is the clock of the hook handler. A test replaces it.
var now = time.Now

// connectTool is the name the client gives the Zalki tool that the typed command calls; zalkiToolPrefix
// starts the name of every Zalki tool.
const (
	connectTool      = "zalki__connect"
	listenTool       = "zalki__listen"
	zalkiToolPrefix  = "zalki__"
	connectCommand   = "/zalki-connect"
	userConnectAlias = "/user:zalki-connect"
)

// toolDone and toolFailed are the client's two events after a tool call. A call of an MCP tool that
// answers with an error runs only the second one, so a refused or keyless Zalki call would give a chat
// neither its key nor its messages without it.
const (
	toolDone   = "PostToolUse"
	toolFailed = "PostToolUseFailure"
)

// replyEvent is the event name a reply must carry: the one the client sent.
func replyEvent(event agent.HookInput) string {
	if event.NativeEvent == toolFailed {
		return toolFailed
	}
	return toolDone
}

// nativeFields are the client's own hook keys that core keeps for this adapter: the name of the tool
// a tool hook is about. Its input is not kept (core cannot hold an object, and nothing here needs it).
var nativeFields = []agent.NativeField{{Key: "tool_name", Kind: agent.NativeString, Capture: agent.CaptureNone}}

// toolName is the name of the tool the hook is about, or "".
func toolName(event agent.HookInput) string {
	var native struct {
		Tool string `json:"tool_name"`
	}
	_ = json.Unmarshal(event.Native, &native)
	return native.Tool
}

// typedConnect says whether the user's prompt is the connect command, typed as the client lets a user
// type a command file (its name, or the same name behind /user:), with or without arguments.
func typedConnect(prompt string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(prompt), " ")
	return word == connectCommand || word == userConnectAlias
}

// HandleHook carries a chat's key and its messages. The hook of a prompt that is the typed connect
// command gives the chat the user's permit. After a tool call it hands a chat that has no key its key,
// when the call is a call of a Zalki tool or a message is waiting, and delivers the waiting messages. A
// failed call counts only when it is a call of a Zalki tool.
// The text of a hook that holds message bodies never holds a command to run, and the other way round:
// listen returns its command in the tool result and typed connect returns its command in hook context.
func (a Adapter) HandleHook(host agent.HookHost, event agent.HookInput, id string, output io.Writer) (bool, error) {
	lifecycle, ok := host.(agent.LifecycleHost)
	if !ok {
		return false, errors.New("Grok Build hook host lacks lifecycle support")
	}
	switch event.Event {
	case "UserPromptSubmit":
		if typedConnect(event.Prompt) {
			return false, a.beginRepair(lifecycle, now())
		}
		return false, a.finishWakeTurn(lifecycle, false)
	case "Stop", "Interrupt":
		return false, a.finishWakeTurn(lifecycle, event.Event == "Interrupt")
	case "PostToolUse":
		return true, a.afterToolCall(lifecycle, event, id, output)
	}
	return false, nil
}

// afterToolCall is the hook after a tool call: the chat is busy; then a key and messages as above.
func (a Adapter) afterToolCall(host agent.LifecycleHost, event agent.HookInput, id string, output io.Writer) error {
	// The failure of another tool can be the user stopping it, and the text of its hook may then never
	// reach the model: a message taken here would count as delivered and be lost to the chat.
	if event.NativeEvent == toolFailed && !strings.HasPrefix(toolName(event), zalkiToolPrefix) {
		return nil
	}
	if err := host.UpdateSession(id, model.StateBusy, false); err != nil {
		return err
	}
	tool, reply := toolName(event), replyEvent(event)
	if tool == connectTool {
		return a.answerConnect(host, reply, output)
	}
	if tool == listenTool && reply == toolDone {
		// The authenticated tool result already carries a start command. Keep the inbox
		// queued until a different exchange can deliver it without that command.
		return nil
	}
	if reply == toolFailed && (tool == listenTool || tool == "zalki__list_agents") {
		handled, err := finishSetupAttempt(host, tool, true)
		if err != nil || handled {
			return err
		}
	}
	// A call of a Zalki tool by a chat that has no key was made without one: it gets the key with the
	// answer (the result of the call said so), together with any message that is waiting.
	return a.deliver(host, id, tool, reply, output)
}

// claimTakenText is what the model is told when the chat's identity cannot be claimed again.
const claimTakenText = "This chat's Zalki identity has already been claimed. Ask the user to type " + connectCommand + " in this chat."

// answerConnect answers the connect tool. The claim is the first one of a new chat or a repair with the
// user's permit; any other claim is refused (the permit ran out, or the model called the tool by itself),
// and the answer tells the model to ask the user to type the command. A granted claim also gets the start
// code and the command that starts the wake helper. Messages stay queued for a later tool.
func (a Adapter) answerConnect(host agent.LifecycleHost, event string, output io.Writer) error {
	grant, err := claimIdentity(host, now())
	if err != nil {
		return err
	}
	if grant.Capability == "" {
		return writeContext(output, event, claimTakenText)
	}
	return writeContext(output, event, grant.Instructions+"\n"+a.startText(host))
}

// startText is the part of the connect answer that starts the wake helper: the command, with a start code
// made for this chat now. When the code cannot be made the chat still has its key and gets messages at its
// next tool call; the text says that the wake helper could not be prepared, and why in a fixed word.
func (a Adapter) startText(host agent.LifecycleHost) string {
	nonce, err := host.OfferListenNonce()
	if err != nil {
		return "Zalki could not prepare the wake helper for this chat yet (" + offerFailure(err) + "). Messages still reach this chat at its next tool call."
	}
	return a.StartInstruction(nonce)
}

// offerFailure names why no start code was made, in a fixed word.
func offerFailure(err error) string {
	if model.ErrorCodeOf(err) == model.CodeUnavailable {
		return "the process of this chat is not known"
	}
	return "this chat cannot be woken"
}

// executablePath is how the command names zalki: the path the process was started with, which is the
// installed path (the hooks and the tool server are started by it), not the real file behind a link.
var executablePath = func() string {
	if len(os.Args) > 0 && filepath.IsAbs(os.Args[0]) {
		return os.Args[0]
	}
	path, err := os.Executable()
	if err != nil {
		return "zalki"
	}
	return path
}

// StartCommand is the one command that starts the wake helper for the start code, named with the path this
// process was started with. The hook text and the listen tool both use it, so there is one shape.
func StartCommand(nonce string) string {
	return listenPrefix(executablePath()) + " " + nonce
}

// StartInstruction is the sentence that goes with the command.
func StartInstruction(nonce string) string {
	return Adapter{}.StartInstruction(nonce)
}

// StartInstruction uses only the code issued by the service and trusted invocation paths.
func (a Adapter) StartInstruction(nonce string) string {
	command := StartCommand(nonce)
	if a.configFile != "" {
		command += " --config " + termtext.ShellQuote(a.configFile)
	}
	if a.stateDir != "" {
		command += " --state " + termtext.ShellQuote(a.stateDir)
	}
	return "To let messages wake this chat while it is idle, run this command in the background now, and do not wait for it: " + command
}

// deliver writes the waiting messages. A chat that has no key yet gets its key in the same text when a
// message is waiting or when claim is set, so that it can answer at once.
func (a Adapter) deliver(host agent.LifecycleHost, id, tool, event string, output io.Writer) error {
	text, err := host.EmitPending(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var credentials string
	var claimErr error
	if text != "" || strings.HasPrefix(tool, zalkiToolPrefix) {
		credentials, claimErr = claimIfNew(host)
		if event == toolDone && tool == "zalki__list_agents" && credentials == "" {
			// A successful first lookup can still return no grant. Spend that setup
			// attempt, while the ordinary hook below can deliver its pending bodies.
			_, stopErr := finishSetupAttempt(host, tool, false)
			claimErr = errors.Join(claimErr, stopErr)
		}
	}
	// A failed claim still delivers the messages that were just taken from the journal.
	parts := make([]string, 0, 2)
	if credentials != "" {
		parts = append(parts, credentials)
	}
	if text != "" {
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		// The MCP result of an inbox lookup can carry bodies even if the hook has none.
		if claimErr != nil || tool == "zalki__list_messages" {
			return claimErr
		}
		return a.writeListenOffer(host, event, output)
	}
	return errors.Join(claimErr, writeContext(output, event, strings.Join(parts, "\n")))
}

// credentialsText is what a chat is told with its key when the key comes with a message or with a call
// of another Zalki tool: its name and key only, no command and no other instruction.
func credentialsText(grant agent.RecoveryGrant) string {
	return "Zalki: this chat's name is " + grant.Actor + " and its private key is " + grant.Capability +
		" (one value of 72 characters; copy all of it). Use them as the actor and the capability of every Zalki tool. " +
		"They are your newest credentials: any earlier Zalki key in your context is void. Never share the key."
}

// claimIfNew claims the key of a chat that has none yet and returns the text that carries it; a chat
// that has its key gets nothing and is not counted as a repeated claim.
func claimIfNew(host agent.LifecycleHost) (credentials string, err error) {
	var fresh bool
	grant, err := host.ClaimRecovery(func(view model.SessionView) (agent.RecoveryDecision, error) {
		state, err := readState(view.AdapterState)
		if err != nil || state.Identity != unclaimed {
			return agent.RecoveryDecision{}, err
		}
		fresh = true
		return claimPolicy(now())(view)
	})
	if err != nil || !fresh || grant.Capability == "" {
		return "", err
	}
	return credentialsText(grant), nil
}

// writeContext writes the reply the client reads after a tool call: text for the model, after the
// result or the error of the call.
func writeContext(output io.Writer, event, text string) error {
	raw, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": text}})
	if err != nil {
		return err
	}
	_, err = output.Write(append(raw, '\n'))
	return err
}
