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

// addHistory appends an entry. A full history drops its oldest middle entry,
// so the first and the latest entries stay.
func (msg *Message) addHistory(entry HistoryEntry) {
	if len(msg.History) >= maxHistory {
		msg.History = append(msg.History[:1], msg.History[2:]...)
	}
	msg.History = append(msg.History, entry)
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
