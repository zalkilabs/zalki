package antigravity

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
	"github.com/zalkilabs/zalki/internal/platform"
)

var _ agent.CheckAdapter = Adapter{}

// lookAgy and ownedByUser are replaced by tests.
var (
	lookAgy     = func() (string, error) { return exec.LookPath("agy") }
	ownedByUser = platform.OwnedByUser
)

// Checks gives the doctor's Antigravity notes about tool permissions and the wake helper.
func (a Adapter) Checks(in agent.DiagnosticInput) []agent.Check {
	if !in.Found || !filepath.IsAbs(in.Home) {
		return nil
	}
	var checks []agent.Check
	switch {
	case toolPermissionMissing(in.Home):
		checks = append(checks, agent.Check{
			Name:   "Antigravity: no allow rule for the Zalki tools",
			Status: "note",
			Reply:  true,
			Fix:    "approve the Zalki tools when agy asks, or add mcp(" + ownedEntry + "/*) to its allow rules (a headless agy run denies them without it)",
		})
	case replyPermissionMissing(in.Home):
		checks = append(checks, agent.Check{
			Name:   "Antigravity: no allow rule for " + replyTool,
			Status: "note",
			Reply:  true,
			Fix:    "approve " + replyTool + " when agy asks, or add mcp(" + ownedEntry + "/" + replyTool + ") or mcp(" + ownedEntry + "/*) to its allow rules, so chats can answer messages (a headless agy run denies it without it)",
		})
	}
	if a.wake && in.HasSessions && in.Binary != "" {
		checks = append(checks, agent.Check{
			Name:   "Antigravity: a chat is asked once for each start or resume to run the wake helper",
			Status: "note",
			Fix:    "if you said no or it failed, ask the chat to run this command outside the terminal sandbox: " + clientconfig.ListenCommand(in.Binary, []string{"--config", in.ConfigFile, "--state", in.StateDir}, "agy-listen", "--start"),
		})
	}
	if a.wake && agyOwnedByAnother() {
		checks = append(checks, agent.Check{
			Name:   "Antigravity: the agy program is not owned by you, so the wake helper will not start and idle chats are not woken",
			Status: "note",
			Fix:    "install agy in your own folder, or turn idle wake off: zalki config set antigravity.idle_wake false",
		})
	}
	return checks
}

// agyOwnedByAnother says whether the agy program that the PATH finds is a file of
// another user. A program that cannot be found or read is not reported here.
func agyOwnedByAnother() bool {
	path, err := lookAgy()
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(resolved)
	return err == nil && !ownedByUser(info)
}
