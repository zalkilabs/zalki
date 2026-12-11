package bus

import (
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestARegistrationKeepsOnlyItsLiveOwnersListener(t *testing.T) {
	store := screenStore(t)
	lease, chat, owner := armedOfferLease(t, store)
	current := mustSession(t, store, chat.ID)
	if err := store.readLocked(func() error {
		assertRegistrationListenerChecks(t, store, current, owner)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Keep the previous record in memory after the helper releases its lock.
	lease.Close(nil)
	if err := store.readLocked(func() error {
		if retainedRegistrationListener(store, current, &owner) != nil {
			t.Error("a listener without its lifetime lock was retained")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func assertRegistrationListenerChecks(t *testing.T, store Store, current model.Session, owner model.ProcessRef) {
	t.Helper()
	if got := retainedRegistrationListener(store, current, &owner); got == nil || *got != *current.Listener {
		t.Fatal("a live helper for the same registration and owner was dropped")
	}
	unknown := owner
	unknown.Start += "-old"
	earlierOwner, earlierGeneration, goneSocket := current, current, current
	earlierOwner.Owner = &unknown
	earlierGeneration.Generation = newID()
	gone := *current.Listener
	gone.Endpoint.Path = filepath.Join(t.TempDir(), "missing.sock")
	goneSocket.Listener = &gone

	for _, example := range []struct {
		name   string
		record model.Session
		owner  *model.ProcessRef
	}{
		{"no named owner", current, nil},
		{"different owner fingerprint", current, &unknown},
		{"unverifiable owner", earlierOwner, &unknown},
		{"old generation", earlierGeneration, &owner},
		{"missing socket", goneSocket, &owner},
	} {
		verified := store.acceptedOwner(current.Kind, example.owner)
		if retainedRegistrationListener(store, example.record, verified) != nil {
			t.Errorf("%s: a stale lease was retained", example.name)
		}
	}
}
