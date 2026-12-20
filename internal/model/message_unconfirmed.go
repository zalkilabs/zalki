package model

import "time"

// UnconfirmedNote is the public text of a message that stayed an attempt for good: nobody can
// tell whether it arrived.
const UnconfirmedNote = "Zalki could not confirm delivery. The message may have arrived."

// RestartedChatNote is what the sender reads when a replacement makes a pending delivery uncertain.
const RestartedChatNote = "This chat restarted. The message may have arrived. Check with the recipient before sending it again."

// ReplacedChatNote is what the sender reads when the owner replaces a chat while a message waits for it.
const ReplacedChatNote = "This chat was replaced. The message may have arrived. Check before sending it again."

// ClosedChatNote is what the sender reads while a message waits for a chat that was closed.
const ClosedChatNote = "Queued. The chat is closed."

// WaitsForHook reports whether the journal still holds a delivery for a hook.
func (msg Message) WaitsForHook() bool {
	return HookPendingStatus(msg.Status) && msg.AcknowledgedAt == ""
}

// SettleReplaced ends a pending delivery after the chat's registration changes.
// The previous chat may have read the body through its inbox.
func (msg *Message) SettleReplaced() error {
	if !msg.WaitsForHook() {
		return NewError(CodeInvalidTransition, "only a pending delivery can be settled on replacement")
	}
	msg.settleUnknown(RestartedChatNote)
	return nil
}

// SettleReplacedByOwner ends a delivery with no outcome when the owner replaces the chat: a
// pending delivery or an open attempt. The old chat may have read the body.
func (msg *Message) SettleReplacedByOwner() error {
	if !msg.WaitsForHook() && !msg.IsOpenAttempt() {
		return NewError(CodeInvalidTransition, "only a delivery with no outcome can be settled on replacement")
	}
	msg.settleUnknown(ReplacedChatNote)
	return nil
}

// IsOpenAttempt says that the message is still an attempt with no outcome: no receipt was
// written, nobody acknowledged it, and no permission prompt holds it.
func (msg Message) IsOpenAttempt() bool {
	return msg.Status == StatusAttempting && !msg.Held && msg.Receipt == nil && msg.AcknowledgedAt == ""
}

// AttemptStart is when the message last became an attempt: the latest history entry with that
// status (a message released from a permission prompt starts a new attempt), or its creation
// time when it has no history. A time that cannot be read gives false.
func (msg Message) AttemptStart() (time.Time, bool) {
	at := msg.CreatedAt
	for i := len(msg.History) - 1; i >= 0; i-- {
		if msg.History[i].Status == StatusAttempting {
			at = msg.History[i].At
			break
		}
	}
	start, err := time.Parse(time.RFC3339Nano, at)
	return start, err == nil
}

// UnconfirmedFor says that the message has been an open attempt for at least grace at now.
// A grace of zero or less turns the rule off.
func (msg Message) UnconfirmedFor(grace time.Duration, now time.Time) bool {
	if grace <= 0 || !msg.IsOpenAttempt() {
		return false
	}
	start, ok := msg.AttemptStart()
	return ok && now.Sub(start) >= grace
}

// SettleUnconfirmed ends an open attempt as unknown. It does not carry, replay or resend the message.
func (msg *Message) SettleUnconfirmed() error {
	if !msg.IsOpenAttempt() {
		return NewError(CodeInvalidTransition, "only an open attempt can be settled as unconfirmed")
	}
	msg.settleUnknown(UnconfirmedNote)
	return nil
}

func (msg *Message) settleUnknown(note string) {
	at := Timestamp()
	msg.Status, msg.Held = StatusUnknownTimeout, false
	msg.addHistory(HistoryEntry{At: at, Status: StatusUnknownTimeout})
	msg.Receipt = &Receipt{At: at, Status: StatusUnknownTimeout, Code: CodeUnavailable, Error: note}
}
