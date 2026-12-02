package bus_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// wakeHookAdapter is a client that reads its messages from hooks and can be
// woken while idle, like Cursor with a listener.
func wakeHookAdapter(kind string) *fakeAdapter {
	return &fakeAdapter{kind: kind, caps: model.ReceiveCapabilities{
		IdleWake: true, Delivery: "fake_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, HookDelivery: true,
	}, deliver: func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusWakeWritten)
	}}
}

type wakeFixture struct {
	store  bus.Store
	target agent
	svc    bus.Service
	sender agent
}

func newWakeFixture(t *testing.T, target *fakeAdapter, perPair, perReceiver int) wakeFixture {
	t.Helper()
	store := newStore(t, nativeAdapter("alpha"), target).With(bus.WithWakeLimits(perPair, perReceiver))
	return wakeFixture{store: store, svc: bus.Service{Store: store}, sender: register(t, store, "alpha"), target: register(t, store, target.kind)}
}

func (f wakeFixture) send(t *testing.T, from agent, body string) model.Message {
	t.Helper()
	msg, err := f.svc.Send(context.Background(), bus.SendRequest{Actor: from.ID, Capability: from.Key, To: f.target.ID, Body: body, MessageID: newUUID(t)})
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestWakeLimitStoresForAHookChatWithoutWakingIt(t *testing.T) {
	target := wakeHookAdapter("beta")
	f := newWakeFixture(t, target, 2, 0)
	for i := range 2 {
		if msg := f.send(t, f.sender, "within"); msg.WakeNote != "" || target.transportCalls() != i+1 {
			t.Fatalf("send %d: note %q, transport calls %d", i, msg.WakeNote, target.transportCalls())
		}
	}
	msg := f.send(t, f.sender, "over the limit")
	const want = "Stored without waking: you have woken this chat 2 times in the last hour (the limit is 2). It gets the message when it next runs."
	if msg.WakeNote != want || msg.Status != model.StatusPendingActivity || target.transportCalls() != 2 {
		t.Fatalf("note %q, status %s, transport calls %d", msg.WakeNote, msg.Status, target.transportCalls())
	}
	context, err := f.store.EmitPending(f.target.ID)
	if err != nil || !strings.Contains(context, "over the limit") {
		t.Fatalf("the stored message was not delivered at the next hook: %q, %v", context, err)
	}
	// The late arrival is explained to the chat: one clause, before the held message only.
	const clause = "(held under 1 min: wake limit)\n"
	clauseAt, overAt := strings.Index(context, clause), strings.Index(context, "over the limit")
	if strings.Count(context, "(held") != 1 || clauseAt < 0 || clauseAt > overAt || strings.Contains(context[clauseAt:overAt], "within") {
		t.Fatalf("the held clause is missing or on the wrong message: %q", context)
	}
}

func TestWakeLimitWarnsTheSenderOfANativeChatAndStillDelivers(t *testing.T) {
	target := nativeAdapter("beta")
	f := newWakeFixture(t, target, 2, 0)
	f.send(t, f.sender, "one")
	f.send(t, f.sender, "two")
	msg := f.send(t, f.sender, "three")
	const want = "Delivered, but you have woken this chat 2 times in the last hour (the limit is 2). If you and this chat keep answering each other, stop."
	if msg.WakeNote != want || msg.Status != model.StatusSubmitted || target.transportCalls() != 3 {
		t.Fatalf("note %q, status %s, transport calls %d", msg.WakeNote, msg.Status, target.transportCalls())
	}
}

func TestWakeLimitPerReceiverNamesTheChat(t *testing.T) {
	f := newWakeFixture(t, wakeHookAdapter("beta"), 0, 2)
	other := register(t, f.store, "alpha")
	f.send(t, f.sender, "one")
	f.send(t, other, "two")
	msg := f.send(t, f.sender, "three")
	const want = "Stored without waking: this chat was woken 2 times in the last hour (the limit is 2). It gets the message when it next runs."
	if msg.WakeNote != want {
		t.Fatalf("note %q", msg.WakeNote)
	}
}

func TestABusyChatUsesNoWakeBudget(t *testing.T) {
	f := newWakeFixture(t, nativeAdapter("beta"), 1, 1)
	if err := f.store.Update(f.target.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if msg := f.send(t, f.sender, "busy"); msg.WakeNote != "" {
			t.Fatalf("a busy chat was counted: %q", msg.WakeNote)
		}
	}
	if _, err := os.Stat(filepath.Join(f.store.Dir(), "wakes")); !os.IsNotExist(err) {
		t.Fatalf("a busy chat wrote a wake record: %v", err)
	}
}

func TestAChatThatCannotBeWokenUsesNoWakeBudget(t *testing.T) {
	asleep := &fakeAdapter{kind: "beta", caps: model.ReceiveCapabilities{
		Delivery: "fake_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, HookDelivery: true,
	}, deliver: func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusPendingActivity)
	}}
	f := newWakeFixture(t, asleep, 1, 1)
	for range 4 {
		if msg := f.send(t, f.sender, "no wake"); msg.WakeNote != "" {
			t.Fatalf("a chat without idle wake was counted: %q", msg.WakeNote)
		}
	}
}

func TestAnExactRetryCostsNoWake(t *testing.T) {
	target := nativeAdapter("beta")
	f := newWakeFixture(t, target, 1, 0)
	request := bus.SendRequest{Actor: f.sender.ID, Capability: f.sender.Key, To: f.target.ID, Body: "once", MessageID: newUUID(t)}
	for range 3 {
		if msg, err := f.svc.Send(context.Background(), request); err != nil || msg.WakeNote != "" {
			t.Fatalf("retry: note %q, %v", msg.WakeNote, err)
		}
	}
	if target.transportCalls() != 1 {
		t.Fatalf("transport calls = %d, want 1", target.transportCalls())
	}
}
