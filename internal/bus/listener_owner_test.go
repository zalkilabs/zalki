package bus

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestListenerOwnerUsesCurrentStoreOptions(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	registry, err := agent.NewRegistry(stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	configured := store.With(WithRegistry(registry))
	_, want := registry.Lookup("cursor")
	if want == nil {
		t.Fatal("the alternate registry unexpectedly has the listener client")
	}
	checkUncodedListenerOptions(t, store, configured, session, key, want)
	checkCodedListenerOptions(t, store, configured, session, key, want)
}

func requireListenerOptionRefusal(t *testing.T, err, want error) {
	t.Helper()
	if err == nil || err.Error() != want.Error() || model.ErrorCodeOf(err) != model.ErrorCodeOf(want) {
		t.Fatalf("the current registry was not used: %v; want %v", err, want)
	}
}

func requireListenerOfferBytes(t *testing.T, path string, before []byte, purpose string) {
	t.Helper()
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal(purpose, err)
	}
}

func closeAcquiredListenerOffer(t *testing.T, lease *Lease, err error, purpose string) {
	t.Helper()
	if err != nil {
		t.Fatal(purpose, err)
	}
	if lease == nil {
		t.Fatal(purpose, "no lease returned")
	}
	lease.Close(nil)
}

func checkUncodedListenerOptions(t *testing.T, store, configured Store, session model.Session, key string, want error) {
	t.Helper()
	requireListenerOptionRefusal(t, listeners(configured).recordOffer(session.ID), want)
	path := listenOfferPath(store.dir, session.ID)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the refused recording left an offer: %v", err)
	}
	if err := listeners(store).recordOffer(session.ID); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = listeners(configured).issueNonce(session.ID, key)
	requireListenerOptionRefusal(t, err, want)
	lease, err := listeners(configured).acquireByConversation("cursor", nativeOf(session))
	if lease != nil {
		lease.Close(nil)
		t.Fatal("the copied Store acquired an unsupported listener")
	}
	requireListenerOptionRefusal(t, err, want)
	requireListenerOfferBytes(t, path, before, "a refusal used or replaced the original offer")
	lease, err = listeners(store).acquireByConversation("cursor", nativeOf(session))
	closeAcquiredListenerOffer(t, lease, err, "the original registry did not retain its valid offer")
}

func checkCodedListenerOptions(t *testing.T, store, configured Store, session model.Session, key string, want error) {
	t.Helper()
	nonce, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	path := listenOfferPath(store.dir, session.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := listeners(configured).acquireByNonce("cursor", nativeOf(session), nonce)
	if lease != nil {
		lease.Close(nil)
		t.Fatal("the copied Store redeemed an unsupported listener")
	}
	requireListenerOptionRefusal(t, err, want)
	requireListenerOfferBytes(t, path, before, "the refused coded start spent the original code")
	lease, err = listeners(store).acquireByNonce("cursor", nativeOf(session), nonce)
	closeAcquiredListenerOffer(t, lease, err, "the original registry could not redeem its retained code")
}

func TestListenerNilProofTableRefusesBeforeSpending(t *testing.T) {
	t.Run("conversation", func(t *testing.T) { checkNilListenerProofTable(t, false) })
	t.Run("nonce", func(t *testing.T) { checkNilListenerProofTable(t, true) })
}

func listenerProofOfferFixture(t *testing.T, coded bool) (Store, model.Session, string) {
	t.Helper()
	store := callStore(t)
	session, key := keyedSession(t, store)
	var nonce string
	var err error
	if coded {
		nonce, err = listeners(store).issueNonce(session.ID, key)
	} else {
		err = listeners(store).recordOffer(session.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	return store, session, nonce
}

func acquireListenerProofOffer(s Store, coded bool, conversation, nonce string) (*Lease, error) {
	if coded {
		return listeners(s).acquireByNonce("cursor", conversation, nonce)
	}
	return listeners(s).acquireByConversation("cursor", conversation)
}

func checkMissingListenerProofValidation(t *testing.T, without Store, session model.Session, nonce string, coded bool) {
	t.Helper()
	if lease, err := acquireListenerProofOffer(without, coded, "bad\nconversation", nonce); lease != nil || model.ErrorCodeOf(err) != model.CodeInvalidInput {
		t.Fatalf("malformed conversation must precede the missing table: %v", err)
	}
	if coded {
		if lease, err := listeners(without).acquireByNonce("cursor", nativeOf(session), ""); lease != nil || !errors.Is(err, errWrongStartCode) || err.Error() != errWrongStartCode.Error() {
			t.Fatalf("malformed code must precede the missing table: %v", err)
		}
	}
	if lease, err := acquireListenerProofOffer(without, coded, nativeOf(session), nonce); lease != nil || model.ErrorCodeOf(err) != model.CodeInternal || err.Error() != "internal: this store does not issue proofs" {
		t.Fatalf("missing-table refusal changed: %v", err)
	}
}

func requireNoLiveListenerProofs(t *testing.T, store Store) {
	t.Helper()
	store.grants.mu.Lock()
	open := len(store.grants.active)
	store.grants.mu.Unlock()
	if open != 0 {
		t.Fatalf("acquisition/close left %d proofs", open)
	}
}

func checkNilListenerProofTable(t *testing.T, coded bool) {
	t.Helper()
	store, session, nonce := listenerProofOfferFixture(t, coded)
	path := listenOfferPath(store.dir, session.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	without := store.With()
	without.grants = nil
	checkMissingListenerProofValidation(t, without, session, nonce, coded)
	requireListenerOfferBytes(t, path, before, "an early refusal changed the offer")
	if without.grants != nil {
		t.Fatal("acquisition initialized a new table")
	}
	lease, err := acquireListenerProofOffer(store, coded, nativeOf(session), nonce)
	closeAcquiredListenerOffer(t, lease, err, "the valid original caller could not take the retained offer")
	requireNoLiveListenerProofs(t, store)
}
