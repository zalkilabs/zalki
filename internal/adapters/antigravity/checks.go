package antigravity

import (
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
)

var _ agent.CheckAdapter = Adapter{}

// Checks gives the doctor's checklist lines about Antigravity's tool permission.
// The hooks and MCP files are checked for every client by the doctor's settings
// check, so this adds only what is Antigravity's own. A missing allow rule is
// advice, not a failure (agy asks the user, and only a headless run denies). With
// no Zalki rule at all the chat cannot use any tool; with rules that leave out
// reply_message it can send but not answer. Both lines limit the reply support the
// doctor reports.
func (Adapter) Checks(in agent.DiagnosticInput) []agent.Check {
	if !in.Found || !filepath.IsAbs(in.Home) {
		return nil
	}
	switch {
	case toolPermissionMissing(in.Home):
		return []agent.Check{{
			Name:   "Antigravity: no allow rule for the Zalki tools",
			Status: "note",
			Reply:  true,
			Fix:    "approve the Zalki tools when agy asks, or add mcp(" + ownedEntry + "/*) to its allow rules (a headless agy run denies them without it)",
		}}
	case replyPermissionMissing(in.Home):
		return []agent.Check{{
			Name:   "Antigravity: no allow rule for " + replyTool,
			Status: "note",
			Reply:  true,
			Fix:    "approve " + replyTool + " when agy asks, or add mcp(" + ownedEntry + "/" + replyTool + ") or mcp(" + ownedEntry + "/*) to its allow rules, so chats can answer messages (a headless agy run denies it without it)",
		}}
	}
	return nil
}
