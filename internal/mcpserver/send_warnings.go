package mcpserver

import (
	"fmt"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// sendWarnings are plain sentences about the receiver of a message that was
// just sent: it shows no activity for a long time and is not known to be open, a permission prompt holds
// several messages, or another live session has the same name. They never
// change where the message went. rows is the discovery list and may be nil.
func sendWarnings(rows []bus.AgentInfo, to string, now time.Time, limits bus.SessionLimits) []string {
	target, found := agentRow(rows, to)
	if !found {
		return nil
	}
	var warnings []string
	for _, text := range []string{inactiveWarning(target, now, limits), heldQueueWarning(target), sameNameWarning(rows, target)} {
		if text != "" {
			warnings = append(warnings, text)
		}
	}
	return warnings
}

func agentRow(rows []bus.AgentInfo, id string) (bus.AgentInfo, bool) {
	for _, row := range rows {
		if row.ID == id {
			return row, true
		}
	}
	return bus.AgentInfo{}, false
}

// rowLabel is the name of a session, or its ID when it has no name.
func rowLabel(row bus.AgentInfo) string {
	if row.Name != "" {
		return row.Name
	}
	return row.ID
}

// inactiveWarning says how long a session has shown no activity, and that Zalki
// cannot tell if it is open. A session known to be open gets none: a quiet chat
// that is open still answers. A session that waits for a permission prompt is
// described by heldQueueWarning instead, and a busy session that may be idle by
// staleBusyNote.
func inactiveWarning(row bus.AgentInfo, now time.Time, limits bus.SessionLimits) string {
	if row.State == model.StateApproval || row.Liveness == model.LivenessAlive || limits.InactiveWarningAfter <= 0 {
		return ""
	}
	if _, stale := limits.BusyStaleFor(row.State, row.UpdatedAt, now); stale {
		return ""
	}
	updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
	if err != nil || now.Sub(updated) < limits.InactiveWarningAfter {
		return ""
	}
	return fmt.Sprintf("%s has had no activity since %s (%s). Zalki cannot tell if it is open.", rowLabel(row), localTime(row.UpdatedAt), waitingAge(now.Sub(updated)))
}

// heldQueueWarning tells that more than one message waits for the receiver's
// permission prompt, and since when.
func heldQueueWarning(row bus.AgentInfo) string {
	if row.State != model.StateApproval || row.ApprovalSince == "" || row.ApprovalHeld < 2 {
		return ""
	}
	return fmt.Sprintf("%d messages are held for %s's permission prompt, the oldest since %s. Its owner has to answer the prompt.", row.ApprovalHeld, rowLabel(row), localTime(row.ApprovalSince))
}

// sameNameWarning names the other live sessions that have the receiver's name.
func sameNameWarning(rows []bus.AgentInfo, target bus.AgentInfo) string {
	if target.Name == "" {
		return ""
	}
	var others []string
	for _, row := range rows {
		if row.Name == target.Name && row.ID != target.ID && row.State != model.StateRetired && row.Liveness != model.LivenessExited {
			others = append(others, row.ID)
		}
	}
	if len(others) == 0 {
		return ""
	}
	return fmt.Sprintf("%d other live session(s) have the name %s: %s.", len(others), target.Name, strings.Join(others, ", "))
}

// staleBusyNote is the note of a send result when the receiver shows busy but
// has had no hook for longer than the limit: the client may be idle, for example
// after an interrupted turn or an API error. It says what happens either way.
func staleBusyNote(row bus.AgentInfo, age time.Duration) string {
	then := "it reads the message at its next prompt"
	// Discovery omits the field for sessions that can wake while idle.
	if row.IdleWake == nil || *row.IdleWake {
		then = "its client starts a new turn with the message"
	}
	return fmt.Sprintf("%s shows busy, but has had no activity since %s (%s), so it may be idle. "+
		"If it is idle, %s. If it is in a long tool call, it gets the message at its next step.",
		rowLabel(row), localTime(row.UpdatedAt), waitingAge(age), then)
}
