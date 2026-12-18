package bus

import (
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// savedSession registers a Codex session with the given name and last activity.
func savedSession(t *testing.T, store Store, name string, age time.Duration) model.Session {
	t.Helper()
	v, _ := register(t, store, "codex")
	v.Name = name
	v.UpdatedAt = time.Now().Add(-age).UTC().Format(time.RFC3339Nano)
	if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
		t.Fatal(err)
	}
	return v
}

func resolvesTo(t *testing.T, store Store, address, want string) {
	t.Helper()
	if got, err := store.resolve(address); err != nil || got.ID != want {
		t.Fatalf("%s resolves to %q (%v), want %s", address, got.ID, err, want)
	}
}

// Age never hides an exact match: a session idle for weeks is still found by
// its exact name and its exact ID, and it is not shown as ended.
func TestAnOldSessionIsStillFoundAndNotShownAsEnded(t *testing.T) {
	store := fixtureStore(t)
	old := savedSession(t, store, "builder", 40*24*time.Hour)
	resolvesTo(t, store, "builder", old.ID)
	resolvesTo(t, store, old.ID, old.ID)
	rows, err := store.Discover()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.ID != old.ID {
			continue
		}
		found = true
		if row.State == model.StateRetired || row.Liveness == model.LivenessExited {
			t.Fatalf("an old session shown as ended: %+v", row)
		}
	}
	if !found {
		t.Fatalf("discovery left out the old session %s", old.ID)
	}
}

// Age never picks a successor: a fresh session with the same name does not take
// the place of an old one. The name is refused as ambiguous, with the ID and
// last activity of each, and the old ID still works.
func TestAFreshSessionDoesNotTakeTheNameOfAnOldOne(t *testing.T) {
	store := fixtureStore(t)
	old := savedSession(t, store, "builder", 40*24*time.Hour)
	fresh := savedSession(t, store, "builder", time.Minute)
	_, err := store.resolve("builder")
	if err == nil {
		t.Fatal("an ambiguous name was resolved")
	}
	for _, want := range []string{"ambiguous session name", old.ID, fresh.ID, "active 40 days ago"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal lacks %q: %v", want, err)
		}
	}
	resolvesTo(t, store, old.ID, old.ID)
	resolvesTo(t, store, fresh.ID, fresh.ID)
}
