package model

// maxHistory is the most entries a message record keeps.
const maxHistory = 16

// HistoryEntry is one change of a message: when it happened, the delivery
// status after it, whether the message was held for a permission prompt, and
// whether the receiver acknowledged it.
type HistoryEntry struct {
	At           string         `json:"at"`
	Status       DeliveryStatus `json:"status"`
	Held         bool           `json:"held,omitempty"`
	Acknowledged bool           `json:"acknowledged,omitempty"`
}

// OpenHistory returns the first entry of a new message: it exists, and its
// delivery is being attempted.
func OpenHistory(at string) []HistoryEntry {
	return []HistoryEntry{{At: at, Status: StatusAttempting}}
}

// addHistory appends an entry to a new slice, so a copy of the message never
// shares entries with the original. A full history drops its oldest middle
// entry, so the first and the latest entries stay.
func (msg *Message) addHistory(entry HistoryEntry) {
	next := make([]HistoryEntry, 0, min(len(msg.History)+1, maxHistory))
	if len(msg.History) >= maxHistory {
		next = append(next, msg.History[0])
		next = append(next, msg.History[2:]...)
	} else {
		next = append(next, msg.History...)
	}
	next = append(next, entry)
	msg.History = next
}

// Acknowledge records that the receiver confirmed the message at the given
// time. It does nothing and returns false when the message is already acknowledged.
func (msg *Message) Acknowledge(at string) bool {
	if msg.AcknowledgedAt != "" {
		return false
	}
	msg.AcknowledgedAt = at
	msg.addHistory(HistoryEntry{At: at, Status: msg.Status, Acknowledged: true})
	return true
}
