package antigravity

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/platform"
)

// WakeText is the only text the helper ever sends to a chat. The peer message
// itself reaches the chat through the normal hook path, inside its envelope.
const WakeText = "[Zalki] New messages were delivered to this chat. Read them in the Zalki system message of this turn and handle them."

// WakeEnv is the client server of the chat to wake.
type WakeEnv = agent.WakeEnv

// Fixed reasons. A reason is the only text of a failed call that leaves this
// package: the raw output of agentapi can hold the address, so it is matched in
// memory and dropped.
const (
	ReasonNoConnection = "no Antigravity connection in this shell"
	ReasonSandbox      = "the helper runs inside the terminal sandbox"
	ReasonGone         = "Antigravity is no longer running"
	ReasonUnknown      = "the wake was not confirmed"
)

// callKind is what a finished agentapi call means for the helper.
type callKind int

const (
	callAccepted callKind = iota // exit 0: sent, not yet proof that the chat ran
	callStop                     // the helper cannot work in this place; stop
	callGone                     // the language server refused the connection
	callUnknown                  // timeout or an answer that is not in the table
)

// callResult is a classified call. reason is set for every kind but accepted.
type callResult struct {
	kind   callKind
	reason string
}

// agentAPITimeout bounds one call; tests make it shorter.
var agentAPITimeout = 5 * time.Second

const maxCapture = 4 << 10

// classify maps the exit status and the output of an agentapi call to a result.
// The strings are those that agy 1.5.19 printed in the live checks.
func classify(exitCode int, output string) callResult {
	if exitCode == 0 {
		return callResult{kind: callAccepted}
	}
	switch {
	case strings.Contains(output, "ANTIGRAVITY_LS_ADDRESS is not set"),
		strings.Contains(output, "missing CSRF token"),
		strings.Contains(output, "Unauthenticated"):
		return callResult{kind: callStop, reason: ReasonNoConnection}
	case strings.Contains(output, "operation not permitted"):
		return callResult{kind: callStop, reason: ReasonSandbox}
	case strings.Contains(output, "connection refused"):
		return callResult{kind: callGone, reason: ReasonGone}
	}
	return callResult{kind: callUnknown, reason: ReasonUnknown}
}

// capture keeps the first maxCapture bytes and drops the rest, so that a noisy
// call cannot fill memory.
type capture struct{ buf bytes.Buffer }

func (c *capture) Write(p []byte) (int, error) {
	if room := maxCapture - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// runAgentAPI runs "agentapi <args...>" with exactly the two variables of the
// language server, in its own process group, and ends it at the timeout.
func runAgentAPI(ctx context.Context, env WakeEnv, args ...string) callResult {
	ctx, cancel := context.WithTimeout(ctx, agentAPITimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, env.Exe, append([]string{"agentapi"}, args...)...) //nolint:gosec // G204: the executable is checked by the caller; the arguments are fixed words and the chat's own id.
	cmd.Env = []string{"ANTIGRAVITY_LS_ADDRESS=" + env.Address, "ANTIGRAVITY_CSRF_TOKEN=" + env.CSRF}
	cmd.Dir = "/"
	platform.GroupChild(cmd)
	cmd.WaitDelay = time.Second
	var out capture
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return callResult{kind: callUnknown, reason: ReasonUnknown}
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return classify(0, "")
	case errors.As(err, &exit):
		return classify(exit.ExitCode(), out.buf.String())
	}
	return callResult{kind: callUnknown, reason: ReasonUnknown}
}

// SendWake asks the chat's language server to run a turn with the fixed text.
func sendWake(ctx context.Context, env WakeEnv) callResult {
	return runAgentAPI(ctx, env, "send-message", env.ConversationID, WakeText)
}

// checkConnection asks for the chat's metadata once, to tell at the start whether
// the helper can reach the language server from where it runs.
func checkConnection(ctx context.Context, env WakeEnv) callResult {
	return runAgentAPI(ctx, env, "get-conversation-metadata", env.ConversationID)
}
