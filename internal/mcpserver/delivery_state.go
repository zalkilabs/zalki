package mcpserver

import (
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// DeliveryState is one plain word for how far a message got. It is computed
// from the stored status and acknowledgement when an answer is built. It is
// never stored, so the stored delivery status and the state format do not change.
type DeliveryState string

const (
	// stateQueued means the message waits to be sent.
	stateQueued DeliveryState = "queued"
	// stateDelivered means the receiver's client has the message; nobody confirmed reading it.
	stateDelivered DeliveryState = "delivered"
	// stateRead means the receiver confirmed it with ack_message or reply_message.
	stateRead DeliveryState = "read"
	// stateFailed means the message was refused or could not be sent.
	stateFailed DeliveryState = "failed"
	// stateUnknown means the message may or may not have arrived.
	stateUnknown DeliveryState = "unknown"
)

// deliveryState names the stored status of a message. An empty status with no
// acknowledgement gives an empty state, so a call that failed before it made a
// message shows no state.
func deliveryState(msg model.Message) DeliveryState {
	if msg.AcknowledgedAt != "" {
		return stateRead
	}
	if msg.IsQueuedForApproval() {
		return stateQueued
	}
	switch msg.Status {
	case "":
		return ""
	case model.StatusAttempting, model.StatusPendingActivity, model.StatusWakeWritten:
		return stateQueued
	case model.StatusSubmitted:
		// A plugin inbox stores the message; the plugin reads it later.
		if strings.HasPrefix(msg.To, "plugin:") || codexResumeQueued(msg) {
			return stateQueued
		}
		return stateDelivered
	case model.StatusTransportWritten, model.StatusContextEmitted:
		return stateDelivered
	case model.StatusNotSent, model.StatusApprovalBlocked, model.StatusCommandFailed:
		return stateFailed
	case model.StatusWakeUncertain, model.StatusUnknownTimeout, model.StatusUnknownWrite, model.StatusQueuedForApproval:
		return stateUnknown
	}
	return stateUnknown
}

// earlierCodexResumeQueueNote is the text that an earlier version stored in the
// receipt of a message that waits in the queue of a Codex chat. Such a message can
// still be unread after an upgrade, so it is still known as queued. Only the
// current note is ever shown.
const earlierCodexResumeQueueNote = "The Codex chat is not loaded right now. The message waits until the chat is resumed."

func codexResumeQueued(message model.Message) bool {
	if message.Status != model.StatusSubmitted || message.Receipt == nil || !strings.HasPrefix(message.To, "codex:") {
		return false
	}
	output := message.Receipt.Output
	return output == model.CodexResumeQueueNote || output == earlierCodexResumeQueueNote
}

// DeliveryReceipt is the result of send_message, reply_message and ack_message.
// It adds the state, and for a send or reply the receiver, to the stored receipt.
type DeliveryReceipt struct {
	MessageReceipt
	// State is one plain word: queued, delivered, read, failed or unknown.
	State DeliveryState `json:"state,omitempty"`
	// To and ToName show who the message went to; ToName is the current name.
	To     string `json:"to,omitempty"`
	ToName string `json:"to_name,omitempty"`
	// ParentAcknowledged is set on a reply: it also acknowledged the message it answers.
	ParentAcknowledged bool `json:"parent_acknowledged,omitempty"`
	// Warnings are plain sentences about the receiver of a message that was
	// sent: long inactivity, a full permission queue, or a second session with
	// the same name. The message went where the sender chose.
	Warnings []string `json:"warnings,omitempty"`
}

// DeliveryView is a message in a list result. For a message the caller sent it
// adds the state and the receiver's current name.
type DeliveryView struct {
	MessageView
	State  DeliveryState `json:"state,omitempty"`
	ToName string        `json:"to_name,omitempty"`
	// History lists what happened to the message, oldest first, and HeldFor says
	// how long it waited for a permission prompt. Messages from before the
	// history existed have neither.
	History []map[string]any `json:"history,omitempty"`
	HeldFor string           `json:"held_for,omitempty"`
}

// discoveryRows lists the agents the caller can see. It is best effort: if
// discovery fails the list is nil.
func discoveryRows(service Bus, args toolArgs) []bus.AgentInfo {
	rows, _, err := service.DiscoverWithWarnings(args.Actor, args.Capability)
	if err != nil {
		return nil
	}
	return rows
}

// agentNames maps the ID of each listed agent with a name to its current name.
func agentNames(rows []bus.AgentInfo) map[string]string {
	names := make(map[string]string, len(rows))
	for _, row := range rows {
		if row.Name != "" {
			names[row.ID] = row.Name
		}
	}
	return names
}

// ackReceipt is the result of ack_message: the message is read.
func ackReceipt(message model.Message, err error, notes uncertainNotes) (DeliveryReceipt, error) {
	receipt, err := messageReceipt(message, err, notes)
	if err == nil && !receipt.Acknowledged && codexResumeQueued(message) {
		receipt.Note = model.CodexResumeQueueNote
	}
	return DeliveryReceipt{MessageReceipt: receipt, State: deliveryState(message)}, err
}

// ackResult runs ack_message and builds its result.
func ackResult(service Bus, args toolArgs) (DeliveryReceipt, error) {
	message, err := service.Ack(args.Actor, args.Capability, args.MessageID)
	return ackReceipt(message, err, service.UncertainDelivery)
}

// sentReceipt builds the result of send_message. It adds the resolved receiver
// (ID and current name), so a wrong address is visible at once.
func sentReceipt(service Bus, args toolArgs) func(model.Message, error) (DeliveryReceipt, error) {
	return func(message model.Message, err error) (DeliveryReceipt, error) {
		receipt, err := ackReceipt(message, err, service.UncertainDelivery)
		if message.To != "" {
			rows := discoveryRows(service, args)
			receipt.To = message.To
			receipt.ToName = agentNames(rows)[message.To]
			if err == nil {
				limits := service.SessionLimits()
				receipt.Warnings = sendWarnings(rows, message.To, clock(), limits)
				if (receipt.State == stateQueued || receipt.State == stateDelivered) &&
					!message.IsQueuedForApproval() && !strings.HasPrefix(message.To, "plugin:") {
					receipt.Note = staleBusyReceiptNote(rows, message, receipt.Note, clock(), limits)
				}
				receipt = withWakeNote(receipt, message)
			}
		}
		return receipt, err
	}
}

// replyReceipt builds the result of reply_message. A reply acknowledges the
// message it answers; the flag is set only when the call returned without error.
func replyReceipt(service Bus, args toolArgs) func(model.Message, error) (DeliveryReceipt, error) {
	send := sentReceipt(service, args)
	return func(message model.Message, err error) (DeliveryReceipt, error) {
		receipt, err := send(message, err)
		receipt.ParentAcknowledged = err == nil && message.ID != ""
		return receipt, err
	}
}

// deliveryView adds the state and the receiver's name, but only for a message
// the actor sent; names maps receiver IDs to current names and may be nil.
func deliveryView(view MessageView, msg model.Message, actor string, names map[string]string) DeliveryView {
	if msg.From != actor {
		return DeliveryView{MessageView: view}
	}
	state := deliveryState(msg)
	if msg.RecipientClosed && state == stateQueued && view.Error == "" {
		view.Error = model.ClosedChatNote
	}
	return DeliveryView{MessageView: view, State: state, ToName: names[msg.To], History: historyObjects(msg), HeldFor: heldFor(msg)}
}

// sentNames returns the names of visible recipients when the page has a sent message.
func sentNames(service Bus, args toolArgs, messages []model.Message) map[string]string {
	for _, msg := range messages {
		if msg.From == args.Actor {
			return agentNames(discoveryRows(service, args))
		}
	}
	return nil
}

func pendingActivityNote(message model.Message) string {
	if message.BusyDelivery != "" {
		return "The chat is busy. The message waits for its next step."
	}
	switch message.Wake {
	case model.WakeNoListener:
		return "The chat has no active listener. The message waits for its next step."
	case model.WakeNextHook, model.WakeUnavailable:
		return "The chat cannot be woken while idle. The message waits for its next step."
	case model.WakeReady:
		// A pending result alone does not confirm a wake.
	}
	return "The message waits for the chat's next step."
}

func wakeDeliveryNote(message model.Message) string {
	if message.BusyDelivery == model.DeliveryNotification {
		return "Target busy; native notification delivery."
	}
	if message.Status == model.StatusWakeWritten {
		return "Wake requested. The message waits for the chat's next step."
	}
	return ""
}

// staleBusyReceiptNote replaces the "Target busy" note when the receiver shows
// busy but has had no activity for longer than the limit.
func staleBusyReceiptNote(rows []bus.AgentInfo, message model.Message, note string, now time.Time, limits bus.SessionLimits) string {
	if message.BusyDelivery == "" || codexResumeQueued(message) {
		return note
	}
	row, found := agentRow(rows, message.To)
	if !found {
		return note
	}
	if age, stale := limits.BusyStaleFor(row.State, row.UpdatedAt, now); stale {
		return staleBusyNote(row, age)
	}
	return note
}

// withWakeNote tells the sender that the message was over a wake limit, without
// hiding what the receipt already says. A message that waits for the receiver's
// next hook gets the wake sentence after its state note; a message that was
// delivered anyway gets it as a warning, after any other warning.
func withWakeNote(receipt DeliveryReceipt, message model.Message) DeliveryReceipt {
	switch {
	case message.WakeNote == "":
	case message.Status == model.StatusPendingActivity:
		if receipt.Note == "" {
			receipt.Note = message.WakeNote
		} else {
			receipt.Note += " " + message.WakeNote
		}
	default:
		receipt.Warnings = append(receipt.Warnings, message.WakeNote)
	}
	return receipt
}
