package mcpserver

import (
	"fmt"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// inactiveAfter is how long a session may show no activity before a send to it
// carries a warning.
const inactiveAfter = 4 * time.Hour

// sendWarnings are plain sentences about the receiver of a message that was
// just sent: it shows no activity for a long time, a permission prompt holds
// several messages, or another live session has the same name. They never
// change where the message went. rows is the discovery list and may be nil.
func sendWarnings(rows []bus.AgentInfo, to string, now time.Time) []string {
	target, found := agentRow(rows, to)
	if !found {
		return nil
	}
	var warnings []string
	for _, text := range []string{inactiveWarning(target, now), heldQueueWarning(target), sameNameWarning(rows, target)} {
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

// inactiveWarning says how long a session has shown no activity. A session that
// waits for a permission prompt is described by heldQueueWarning instead.
func inactiveWarning(row bus.AgentInfo, now time.Time) string {
	if row.State == model.StateApproval {
		return ""
	}
	updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
	if err != nil || now.Sub(updated) < inactiveAfter {
		return ""
	}
	return fmt.Sprintf("%s has had no activity since %s (%s). It may not read this soon.", rowLabel(row), localTime(row.UpdatedAt), waitingAge(now.Sub(updated)))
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
