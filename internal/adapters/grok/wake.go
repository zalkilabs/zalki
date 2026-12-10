package grok

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var (
	_ agent.Listener            = Adapter{}
	_ agent.HealthAdapter       = Adapter{}
	_ agent.RecoveryHintAdapter = Adapter{}
)

// wakeLine is the one line the wake helper prints when a message is waiting. It holds no message text and
// nothing secret. Its end wakes the chat.
const wakeLine = "A Zalki message is waiting. " + handleWake

const handleWake = "Read your messages with `list_messages` first. Reply to messages that need an answer and acknowledge the others before listening again."

// ReceiveCapabilities: a message is delivered at the chat's next hook; an idle chat is woken only while a
// wake helper holds the chat's lease. The helper ends after one wake, so a busy chat keeps next-hook delivery.
func (a Adapter) ReceiveCapabilities(v model.Session) model.ReceiveCapabilities {
	c := model.ReceiveCapabilities{Delivery: "next_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, LifecycleHooks: true, HookDelivery: true, RequiresListener: true}
	if v.Listener != nil {
		c.IdleWake, c.Delivery = true, "native_background_shell_exit"
	}
	return c
}

// Deliver leaves the message for the chat's next hook, and signals the wake helper when one holds the lease.
func (a Adapter) Deliver(ctx context.Context, message model.Message, target model.Session) model.Receipt {
	if target.Listener == nil {
		return model.NewReceipt(model.StatusPendingActivity)
	}
	return wakelisten.Signal(ctx, wakelisten.Hint{MessageID: message.ID, Generation: target.Generation}, target, label+" wake helper")
}

func currentWakePhase(host agent.HealthHost, v model.Session) wakePhase {
	if h, ok := host.(interface {
		ListenerState(model.Session) json.RawMessage
	}); ok {
		return readCycle(h.ListenerState(v)).Phase
	}
	return ""
}

// Health says whether a wake helper holds the lease of the chat now.
func (a Adapter) Health(host agent.HealthHost, v model.Session) (transport, listener string) {
	switch host.Listener(v) {
	case model.ListenerRunning:
		return "native_background_shell_exit", "running"
	case model.ListenerStale:
		return "deferred", "stale"
	case model.ListenerUnleased:
		if currentWakePhase(host, v) != "" {
			return "deferred", "not_armed"
		}
		return "deferred", "legacy_running"
	case model.ListenerNone:
	}
	if currentWakePhase(host, v) == wakeStopped {
		return "deferred", "setup_incomplete"
	}
	return "deferred", "not_armed"
}

// RecoveryHint explains how messages reach a chat whose listener is unavailable.
func (Adapter) RecoveryHint(d model.SessionDiagnostic) string {
	switch d.ListenerHealth {
	case "setup_incomplete":
		return "The wake helper could not start. Messages arrive at the next tool call."
	case "not_armed":
		return "Idle wake is off for this chat. Messages arrive at the next tool call."
	case "stale", "legacy_running":
		return "Type /zalki-connect in that chat to repair its wake helper."
	}
	return ""
}

var errWakeOutput = errors.New("the wake helper could not write its output")

// Listen is the wake helper: it takes the lease with its start code (key; actor is the chat's own
// conversation id), listens on a private socket, prints wakeLine once for a valid hint and ends. A
// refusal prints one fixed sentence that says why and returns the error. Peer text and keys never reach
// the output.
func (a Adapter) Listen(ctx context.Context, acquire func(actor, key string) (agent.ListenerHandle, error), actor, key string, output io.Writer) (resultErr error) {
	lease, err := acquire(actor, key)
	if err != nil {
		_, _ = fmt.Fprintln(output, refusalLine(err))
		return err
	}
	defer func() { lease.Close(resultErr) }()
	listener, cleanup, err := wakelisten.Open("zalki-grok-")
	if err != nil {
		return err
	}
	defer cleanup()
	defer listener.Close() //nolint:errcheck // Serve closes it when it ends.
	endpoint, err := agent.InspectEndpoint(listener.Addr().String())
	if err != nil {
		return err
	}
	if err := lease.Arm(endpoint); err != nil {
		return err
	}
	if err := lease.Confirm(helperRunning); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	checked := make(chan struct{})
	go func(every time.Duration) { defer close(checked); endWhenRevoked(ctx, lease, output, every, cancel) }(revokeCheck)
	defer func() { cancel(); <-checked }()
	wake := func(string) error {
		if _, err := fmt.Fprintln(output, wakeLine); err != nil {
			return fmt.Errorf("%w: %w", errWakeOutput, err)
		}
		cancel() // One wake, then the helper ends: its end wakes the chat.
		return nil
	}
	fatal := func(err error) bool { return errors.Is(err, errWakeOutput) }
	return wakelisten.Serve(ctx, listener, lease, label, wake, fatal, lease.RejectHint)
}

// helperRunning is the chat's state once a wake helper runs for it: the takeover that replaced the helper before
// is over, so the doctor note about it goes. Refused claims stay until the next repair.
func helperRunning(v model.SessionView) (json.RawMessage, error) {
	state, err := readState(v.AdapterState)
	if err != nil {
		return nil, err
	}
	if state.Takeovers == 0 {
		return nil, nil
	}
	state.Takeovers = 0
	return encodeState(state), nil
}

// revokedLine is the one line a helper prints when its lease was taken away by a repair.
const revokedLine = "Zalki ended this wake helper because its lease is no longer active."

// revokeCheck is how often a helper asks whether the chat still records its lease.
var revokeCheck = time.Second

// endWhenRevoked ends the helper once the chat no longer records its lease: a repair (the user's typed
// command) replaced the chat's key and took the lease away. A hint that arrives before this check is refused by the
// lease itself, so a revoked helper never wakes the chat. A handle without the check is never revoked.
func endWhenRevoked(ctx context.Context, lease agent.ListenerHandle, output io.Writer, every time.Duration, end context.CancelFunc) {
	held, ok := lease.(interface{ Held() bool })
	if !ok {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !held.Held() {
				_, _ = fmt.Fprintln(output, revokedLine)
				end()
				return
			}
		}
	}
}

// refusalLine is the fixed sentence for a helper that was refused: it says why in the words of the kind of
// error and never carries the text of the error, which could name a chat.
func refusalLine(err error) string {
	if errors.Is(err, agent.ErrHandoffPending) {
		return "Zalki refused to listen: the previous wake helper has not ended yet."
	}
	code := model.ErrorCodeOf(err)
	if code == model.CodeUnauthorized {
		return "Zalki refused to listen: the start code is wrong, was used or has expired."
	}
	if code == model.CodeConflict {
		return "Zalki refused to listen: this chat already has a wake helper."
	}
	return "Zalki refused to listen: this chat is not known to Zalki or cannot be woken."
}
