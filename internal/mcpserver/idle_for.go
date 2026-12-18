package mcpserver

import (
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
)

// idleForAfter is how long a session must show no activity before its row says
// so. Shorter times are normal turns, not a signal.
const idleForAfter = 10 * time.Minute

// idleForText is the time since the last observed activity of a session, as
// plain words, or "" for the caller's own row, for a recent or unreadable time
// and for a time in the future. It only describes the row: it never changes
// which session a name finds, which rows are shown, or what a send does.
func idleForText(row bus.AgentInfo, now time.Time) string {
	updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
	if row.Self || err != nil || now.Sub(updated) < idleForAfter {
		return ""
	}
	return bus.AgeWords(now.Sub(updated))
}
