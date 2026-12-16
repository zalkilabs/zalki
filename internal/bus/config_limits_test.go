package bus

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestSendLimitsLowerWhatASessionTakes(t *testing.T) {
	service := newTestService(t)
	WithSendLimits(model.FloodLimits{PairPerHour: 2})(&service.Store)
	sender, key, target, _ := registerPair(t, service.Store, "codex", "claude")
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}
	send := func(id string) error {
		_, err := service.Send(t.Context(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, Body: "hello", MessageID: id})
		return err
	}
	first := newID()
	for _, id := range []string{first, newID()} {
		if err := send(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := send(newID()); model.ErrorCodeOf(err) != model.CodeRateLimited || !strings.Contains(err.Error(), "pair hourly cap (2/hour)") {
		t.Fatal("the lowered limit did not refuse", err)
	}
	if err := send(first); err != nil {
		t.Fatal("an exact retry was refused", err)
	}
}

func TestAWatchStaysArmedForTheSetTime(t *testing.T) {
	for _, test := range []struct{ set, want time.Duration }{{0, 12 * time.Hour}, {90 * time.Minute, 90 * time.Minute}} {
		service := newTestService(t)
		WithWatchTTL(test.set)(&service.Store)
		watcher, key, target, _ := registerPair(t, service.Store, "codex", "claude")
		before := time.Now()
		result, err := service.Watch(watcher.ID, key, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		expires, err := time.Parse(time.RFC3339Nano, result.ExpiresAt)
		if err != nil || expires.Before(before.Add(test.want)) || expires.After(time.Now().Add(test.want)) {
			t.Fatalf("set %s: expires %s, %v", test.set, result.ExpiresAt, err)
		}
	}
}
