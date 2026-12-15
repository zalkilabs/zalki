package bus

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func TestOwnerChangeFencesAHelperAlreadyStarting(t *testing.T) {
	other, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Skipf("cannot read the other live process: %v", err)
	}
	replacement := model.ProcessRef{PID: other.PID, Start: other.Start, Role: "client"}
	t.Run("another owner", func(t *testing.T) {
		assertStartingHelperFenced(t, replacement, true)
	})
	t.Run("unverifiable owner", func(t *testing.T) {
		unverifiable := replacement
		unverifiable.Start += "-expired"
		assertStartingHelperFenced(t, unverifiable, false)
	})
}

func assertStartingHelperFenced(t *testing.T, replacement model.ProcessRef, verified bool) {
	t.Helper()
	store, chat, lease := listenerWaitingToArm(t)

	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), chat.NativeID, &replacement)
	change := registrationChange{rule: keepWithCredential, owner: &replacement}
	_, _, preserved, err := registerSessionWith(store, chat.Kind, chat.NativeID, chat.CWD, nil, change, agent.HookInput{Event: "SessionStart", Source: "load"})
	if err != nil || !preserved {
		t.Fatalf("reload must keep the registration while replacing the owner: %v", err)
	}
	// Try after the registration's first write. On a two-write owner update
	// this is the gap before core replaces the old process in the record.
	if err := lease.Arm(listenSocket(t)); err == nil {
		t.Fatal("the old helper armed after the replacement registration published")
	}
	current := mustSession(t, store, chat.ID)
	if current.Generation != chat.Generation || current.KeyHash != chat.KeyHash {
		t.Fatal("the registration generation or key changed")
	}
	if current.Listener != nil || listeners(store).listenerStatus(current) == model.ListenerRunning {
		t.Fatal("the replacement owner inherited an armed listener")
	}
	assertReplacementListenerCycle(t, store, current, lease, &replacement, verified)
}

func assertReplacementListenerCycle(t *testing.T, store Store, current model.Session, lease *Lease, replacement *model.ProcessRef, verified bool) {
	t.Helper()
	cycle := boundListenerCycle(store, current)
	if verified {
		if !isOwnerProcess(current.Owner, replacement) || cycle.CycleID == "" || cycle.CycleID == lease.cycleID {
			t.Fatal("the new owner does not have its own listener cycle")
		}
		return
	}
	if current.Owner != nil || cycle.CycleID != "" {
		t.Fatal("an unverifiable owner kept the old process or its listener cycle")
	}
}

func listenerWaitingToArm(t *testing.T) (Store, model.Session, *Lease) {
	t.Helper()
	store, chat, key := newListenerRegistration(t)
	lease, err := listeners(store).acquireByNonce("grok", chat.NativeID, listenerStartCode(t, store, chat.ID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	if lease.cycleID == "" || mustSession(t, store, chat.ID).Listener != nil {
		t.Fatal("the helper must have redeemed its cycle and still be waiting to arm")
	}
	return store, chat, lease
}

func newListenerRegistration(t *testing.T) (Store, model.Session, string) {
	t.Helper()
	t.Setenv("GROK_HOME", t.TempDir())
	registry, err := agent.NewRegistry(grok.New(), stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	store := StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
	native := newID()
	owner := thisProcess(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), native, &owner)
	chat, key, err := store.Register("grok", native, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	err = store.locked(func() error {
		chat.Owner = &owner
		if err := store.applyAdapterState(&chat, []byte(`{"identity":"issued"}`)); err != nil {
			return err
		}
		if err := store.saveSession(chat); err != nil {
			return err
		}
		initializeListenerCycle(store, model.Session{}, chat, true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, chat, key
}

func listenerStartCode(t *testing.T, store Store, actor, key string) string {
	t.Helper()
	nonce, err := listeners(store).issueNonce(actor, key)
	if err != nil {
		t.Fatal(err)
	}
	return nonce
}

func assertListenerRecordsRevoked(t *testing.T, store Store, actor string) {
	t.Helper()
	for _, path := range []string{cyclePath(store, actor), listenOfferPath(store.dir, actor)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("verified recovery left an old listener record in %s: %v", filepath.Base(filepath.Dir(path)), err)
		}
	}
}

func loadListenerRegistration(store Store, chat model.Session, owner *model.ProcessRef) (model.Session, error) {
	if err := writeAdmissionNativeOwner(chat.NativeConfigDir, chat.NativeID, owner); err != nil {
		return model.Session{}, err
	}
	change := registrationChange{rule: keepWithCredential, owner: owner}
	current, _, _, err := registerSessionWith(store, chat.Kind, chat.NativeID, chat.CWD, nil, change,
		agent.HookInput{Event: "SessionStart", Source: "load"})
	return current, err
}
