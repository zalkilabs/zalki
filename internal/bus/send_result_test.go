package bus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestSendGeneratesIDsAndExplicitRetryNeverResubmits(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, key, to, _ := registerPair(t, store, "cursor", "codex")
	calls := 0
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		calls++
		return model.NewReceipt(model.StatusSubmitted)
	}
	request := SendRequest{Actor: from.ID, Capability: key, To: to.ID, Body: "intentional repeat"}
	first, err := service.Send(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := model.UUID(first.ID); err != nil {
		t.Fatal("missing generated UUID", err)
	}
	request.MessageID = first.ID
	again, err := service.Send(context.Background(), request)
	if err != nil || again.ID != first.ID || calls != 1 {
		t.Fatal("explicit retry resubmitted", err)
	}
	request.MessageID = ""
	second, err := service.Send(context.Background(), request)
	if err != nil || second.ID == first.ID || calls != 2 {
		t.Fatal("identical intentional send was deduplicated", err)
	}
	request.MessageID = "invalid"
	if _, err := service.Send(context.Background(), request); model.ErrorCodeOf(err) != model.CodeInvalidIdentity || calls != 2 {
		t.Fatal("explicit invalid ID was replaced or submitted", err)
	}
}

func TestBusyDeliveryObservationIsNotPersisted(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, key, to, _ := registerPair(t, store, "cursor", "codex")
	if err := store.Update(to.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}
	msg, err := service.Send(context.Background(), SendRequest{Actor: from.ID, Capability: key, To: to.ID, Body: "review"})
	if err != nil || msg.BusyDelivery != model.DeliveryNextTurn {
		t.Fatal("delivery lost busy target timing", err)
	}
	stored, err := store.message(msg.ID)
	if err != nil || stored.BusyDelivery != "" {
		t.Fatal("historical message retained a current-state observation", err)
	}
	encoded, _ := json.Marshal(msg)
	if strings.Contains(string(encoded), "BusyDelivery") || strings.Contains(string(encoded), "busy_delivery") {
		t.Fatal("delivery observation leaked into CLI/journal JSON")
	}
}

func TestPendingWakeObservationIsNotPersisted(t *testing.T) {
	service := newTestService(t)
	from, key, to, _ := registerPair(t, service.Store, "codex", "cursor")
	request := SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: newID(), Body: "review"}
	first, err := service.Send(t.Context(), request)
	if err != nil || first.Status != model.StatusPendingActivity || first.Wake != model.WakeNoListener {
		t.Fatalf("pending send did not carry the wake observation: %q, %v", first.Wake, err)
	}
	again, err := service.Send(t.Context(), request)
	if err != nil || again.Status != first.Status || again.ID != first.ID || again.Wake != "" {
		t.Fatalf("retry did not return the stored message without a wake observation: %v", err)
	}
}

func TestWakeStateUsesAdapterCapabilities(t *testing.T) {
	for _, test := range []struct {
		name    string
		receive model.ReceiveCapabilities
		want    model.WakeState
	}{
		{"ready", model.ReceiveCapabilities{IdleWake: true, RequiresListener: true, HookDelivery: true}, model.WakeReady},
		{"no listener", model.ReceiveCapabilities{RequiresListener: true, HookDelivery: true}, model.WakeNoListener},
		{"next hook", model.ReceiveCapabilities{HookDelivery: true}, model.WakeNextHook},
		{"unavailable", model.ReceiveCapabilities{}, model.WakeUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := wakeState(test.receive); got != test.want {
				t.Fatalf("wake state = %q, want %q", got, test.want)
			}
		})
	}
}
