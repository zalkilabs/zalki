package bus

import (
	"context"
	"log/slog"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// SendRequest identifies a new message and its authenticated sender.
type SendRequest struct {
	Actor, Capability            string
	To, MessageID, Body, ReplyTo string
}

type ReplyRequest struct {
	Actor, Capability string
	MessageID, Body   string
}

type Service struct {
	PluginStartup pluginStartupFormat
	Store         Store
	Runtime       *RuntimeLease
	// PluginInbox is the composition root's local inbox admission policy.
	PluginInbox pluginInboxAdmit
	// PluginSend is the composition root's plugin send-grant check.
	PluginSend pluginSendAdmit
	// Deliver overrides native-inbox transports in isolated tests.
	Deliver func(context.Context, model.Message, model.Session) model.Receipt
}

func (s *Service) Send(ctx context.Context, request SendRequest) (result model.Message, err error) {
	if request.MessageID == "" {
		request.MessageID = newID()
	}
	actor, key, to, id, body := request.Actor, request.Capability, request.To, request.MessageID, request.Body
	defer func() {
		if err != nil {
			s.Store.logEvent(slog.LevelWarn, "message.send_failed", eventData{Actor: actor, Recipient: to, MessageID: id, Err: err})
		}
	}()
	if err := model.ValidateMessageBody(body, key); err != nil {
		return model.Message{}, err
	}
	if reservedMessageID(id) {
		return model.Message{}, model.NewError(model.CodeInvalidInput, "message_id uses a reserved version (8)")
	}
	if model.IsPluginInboxAddress(to) {
		return submitPluginInbox(s.Store, request, s.PluginInbox)
	}
	msg, target, fresh, err := s.Store.ReserveMessage(request)
	if err != nil {
		return msg, markArchivedInRefusal(ctx, s.Store, err)
	}
	if !fresh {
		return msg, nil
	}
	return s.deliverReserved(ctx, msg, target)
}

func (s *Service) deliverReserved(ctx context.Context, msg model.Message, target model.Session) (model.Message, error) {
	id := msg.ID
	adapter, err := s.Store.registry.Lookup(target.Kind)
	if err != nil {
		return model.Message{}, err
	}
	current, held, err := s.revalidateTarget(id, target)
	if held.ID != "" {
		return held, nil
	}
	if err != nil {
		return s.Store.Finish(id, model.Receipt{At: model.Timestamp(), Status: model.StatusNotSent, Error: err.Error()}.WithCause(err))
	}
	return deliverToTarget(ctx, s, adapter, msg, current)
}

// deliverToTarget runs the delivery to a target that was just revalidated: the
// first receipt of a hook delivery, the wake limits, the transport and its receipt.
func deliverToTarget(ctx context.Context, s *Service, adapter agent.Adapter, msg model.Message, target model.Session) (model.Message, error) {
	id := msg.ID
	var err error
	if target.Receive.HookDelivery {
		msg, err = s.Store.Finish(id, model.Receipt{At: model.Timestamp(), Status: model.StatusPendingActivity})
		if err != nil || settledByReplacement(msg) {
			return msg, err // A chat that was replaced meanwhile gets no transport.
		}
	}
	deliver := adapter.Deliver
	target.KeyHash = ""
	if s.Deliver != nil && target.Receive.Inbox == model.InboxNative {
		deliver = s.Deliver
	}
	// The last check under the journal lock is the point where the message is on its
	// way. A replacement that is recorded after it cannot recall the message, so a
	// late receipt ends as unknown. The lock is not held over the transport.
	note, deferred := checkWakeLimits(s.Store, msg, target)
	receipt := model.NewReceipt(model.StatusPendingActivity)
	if deferred {
		receipt.Output = wakeHeldOutput
	} else {
		receipt = s.runTransport(ctx, deliver, msg, target)
	}
	if receipt.Status == model.StatusApprovalBlocked {
		return s.holdTransportApproval(msg)
	}
	result, err := s.Store.Finish(id, receipt)
	if err != nil {
		return result, err
	}
	if target.State == model.StateBusy {
		result.BusyDelivery = target.Receive.BusyDelivery
	}
	if result.Status == model.StatusPendingActivity {
		result.Wake = wakeState(target.Receive)
	}
	result.WakeNote = note
	return result, nil
}

// checkWakeLimits counts the wake that this delivery would be. It applies to an
// idle chat that a message can wake. A chat that reads its messages from hooks
// gets a message over a limit later, without a wake (deferred); any other chat
// has no later delivery, so the message goes on and the sender is warned.
func checkWakeLimits(store Store, msg model.Message, target model.Session) (note string, deferred bool) {
	if target.State != model.StateReady || !target.Receive.IdleWake {
		return "", false
	}
	verdict := spendWake(store, msg, time.Now())
	if !verdict.Over {
		return "", false
	}
	deferred = target.Receive.HookDelivery
	store.logEvent(slog.LevelInfo, "wake.limit_reached", messageEvent(msg))
	return wakeNote(verdict, deferred), deferred
}

// revalidateTarget rechecks the destination under the journal lock, since the
// registration may have changed after reservation. A target in approval state
// is not delivered to: the message is held and returned instead.
func (s *Service) revalidateTarget(id string, target model.Session) (current model.Session, held model.Message, err error) {
	err = s.Store.locked(func() error {
		var err error
		stored, err := s.Store.message(id)
		if err != nil {
			return err
		}
		if err := checkPluginMessageDelivery(s.Store, stored); err != nil {
			return err
		}
		if err := replaceFence(s.Store, target.ID); err != nil {
			return err
		}
		current, err = s.Store.session(target.ID)
		if err != nil {
			return err
		}
		if current.Retired || current.Generation != target.Generation {
			return model.NewError(model.CodeUnavailable, "destination registration changed before delivery")
		}
		if s.Store.sessionLiveness(current) == model.LivenessExited {
			return model.NewError(model.CodeUnavailable, "destination owner process exited before delivery")
		}
		if current.State != model.StateApproval {
			return nil
		}
		if err := approvals(s.Store).holdForApproval(&stored); err != nil {
			return err
		}
		if err := approvals(s.Store).saveReservation(stored); err != nil {
			return err
		}
		held = stored
		return nil
	})
	return current, held, err
}

// runTransport calls the adapter and records the outcome without message content.
func (s *Service) runTransport(ctx context.Context, deliver func(context.Context, model.Message, model.Session) model.Receipt, msg model.Message, target model.Session) model.Receipt {
	s.Store.logEvent(slog.LevelDebug, "transport.started", messageEvent(msg))
	started := time.Now()
	receipt := deliver(ctx, msg, target)
	data := messageEvent(msg)
	data.ReceiptStatus = receipt.Status
	data.DeliveryPath = receipt.Path()
	data.Code = receipt.Code
	data.Err = receipt.Cause()
	data.Agent = target.Kind
	if receipt.Error != "" && data.Code == "" {
		data.Code = model.CodeUnavailable
	}
	data.Duration = time.Since(started)
	s.Store.logEvent(receiptLogLevel(receipt), "transport.completed", data)
	return receipt
}

// receiptLogLevel warns for outcomes where delivery failed or is uncertain.
func receiptLogLevel(receipt model.Receipt) slog.Level {
	switch receipt.Status {
	case model.StatusNotSent, model.StatusCommandFailed, model.StatusUnknownTimeout, model.StatusUnknownWrite, model.StatusWakeUncertain:
		return slog.LevelWarn
	case model.StatusAttempting, model.StatusSubmitted, model.StatusTransportWritten, model.StatusPendingActivity,
		model.StatusWakeWritten, model.StatusContextEmitted, model.StatusApprovalBlocked, model.StatusQueuedForApproval:
		// These outcomes still warn when the receipt carries public error text.
	}
	if receipt.Error != "" {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// Reply uses the journal's exact sender, never the displayed label. Repeating
// the same incoming ID and body reuses the outgoing ID without resubmission.
func (s *Service) Reply(ctx context.Context, request ReplyRequest) (result model.Message, err error) {
	actor, key, id, body := request.Actor, request.Capability, request.MessageID, request.Body
	defer func() {
		if err != nil {
			s.Store.logEvent(slog.LevelWarn, "message.reply_failed", eventData{Actor: actor, MessageID: id, Err: err})
		}
	}()
	if err := model.ValidateMessageBody(body, key); err != nil {
		return model.Message{}, err
	}
	msg, target, fresh, err := replies(s.Store).prepareReply(request)
	if err != nil || !fresh {
		return msg, err
	}
	return s.deliverReserved(ctx, msg, target)
}

// reservedMessageID reports a version 8 UUID, used for server-derived replies,
// plugin sends and watch notices. A sender cannot claim such an ID.
func reservedMessageID(id string) bool {
	return len(id) == 36 && id[14] == '8'
}

// Ack records receipt of a message by its recipient. It calls the Store.
func (s *Service) Ack(actor, key, id string) (model.Message, error) {
	return s.Store.Ack(actor, key, id)
}

// ReadMessages returns a page of the caller's messages.
func (s *Service) ReadMessages(query MessageQuery) (MessageBatch, error) {
	return inboxReads(s.Store).readMessages(query)
}

// DiscoverWithWarnings lists the sessions the caller may see. It calls the Store.
func (s *Service) DiscoverWithWarnings(actor, key string) ([]AgentInfo, int, error) {
	return s.Store.DiscoverWithWarnings(actor, key)
}

// AttestCall finds the session that makes a tool call from the call's _meta.
// attested is false when the _meta has no call key that an adapter declares:
// the call then has no host identity and the capability rules apply. When it is
// true and err is nil, the grant is the proof for this call; the caller must
// Release it when the call ends.
func (s *Service) AttestCall(meta map[string]any) (CallGrant, bool, error) {
	return calls(s.Store).attest(meta)
}
