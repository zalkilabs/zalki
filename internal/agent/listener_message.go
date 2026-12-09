package agent

import (
	"encoding/json"

	"github.com/zalkilabs/zalki/internal/model"
)

// ListenerMessageEvent identifies an operation on the message selected by a listener.
type ListenerMessageEvent uint8

const (
	ListenerWakePrinted ListenerMessageEvent = iota
	ListenerMessageAcknowledged
	ListenerMessageReplied
	ListenerWakePreparing
	ListenerWakeAborted
)

// ListenerCycleAdapter tracks a one-shot helper and its reply in separate listener history.
// Core supplies the recipient's registration and message ID under the journal lock.
// A nil result leaves the state alone.
type ListenerCycleAdapter interface {
	InitialListenerState() json.RawMessage
	ValidListenerState(json.RawMessage) bool
	// PendingListenerMessage names the exact wake awaiting a reply or acknowledgement.
	PendingListenerMessage(json.RawMessage) string
	PrepareListenerStart(view model.SessionView, connect bool) (json.RawMessage, error)
	ListenerMessage(model.SessionView, string, ListenerMessageEvent) (json.RawMessage, error)
}
