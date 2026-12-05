package mcpserver

import (
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// historyStep is one step of what happened to a message: when, and in plain
// words what (created, queued, held, released, delivered, failed, unknown, read).
// It is built from the history stored with the message when an answer is made;
// nothing new is stored.
type historyStep struct {
	at    string
	event string
}

func historySteps(msg model.Message) []historyStep {
	if len(msg.History) == 0 {
		return nil
	}
	steps := make([]historyStep, 0, len(msg.History))
	var previous model.HistoryEntry
	for _, entry := range msg.History {
		event := historyEvent(previous, entry, msg.To)
		if event == string(stateDelivered) && codexResumeQueued(msg) {
			event = string(stateQueued)
		}
		steps = append(steps, historyStep{at: localTime(entry.At), event: event})
		previous = entry
	}
	return steps
}

// historyEvent names one entry: read, held, released after a hold, created for
// the attempt a new message starts with, otherwise the plain word of its status.
func historyEvent(previous, entry model.HistoryEntry, to string) string {
	switch {
	case entry.Acknowledged:
		return "read"
	case entry.Held:
		return "held"
	case previous.Held && (entry.Status == model.StatusAttempting || entry.Status == model.StatusPendingActivity):
		return "released"
	case entry.Status == model.StatusAttempting:
		return "created"
	}
	return string(deliveryState(model.Message{To: to, Status: entry.Status}))
}

// heldFor is how long the message waited for a permission prompt, from the hold
// to the release or refusal. It is empty for a message that was never held or
// is still held (its note then says since when).
func heldFor(msg model.Message) string {
	var held time.Time
	for _, entry := range msg.History {
		at, err := time.Parse(time.RFC3339Nano, entry.At)
		if err != nil {
			continue
		}
		switch {
		case entry.Held && held.IsZero():
			held = at
		case !entry.Held && !held.IsZero():
			return waitingAge(at.Sub(held))
		}
	}
	return ""
}

// historyObjects turns the stored history of a message into steps, oldest first,
// each an object with its local time ("at") and its plain word ("event"), so a
// later step can carry one more key. A message written before the history
// existed has none.
func historyObjects(msg model.Message) []map[string]any {
	steps := historySteps(msg)
	if steps == nil {
		return nil
	}
	out := make([]map[string]any, 0, len(steps))
	for _, step := range steps {
		out = append(out, map[string]any{"at": step.at, "event": step.event})
	}
	return out
}
