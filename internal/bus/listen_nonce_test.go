package bus

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// keyedSession is cursorSession that also keeps the chat's capability.
func keyedSession(t *testing.T, store Store) (model.Session, string) {
	t.Helper()
	session, key, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := thisProcess(t)
	callerUnder(t, &owner)
	return ownedBy(t, store, session, owner), key
}

func acquireByNonce(store Store, session model.Session, nonce string) (*Lease, error) {
	return listeners(store).acquireByNonce("cursor", nativeOf(session), nonce)
}

func TestAStartCodeGivesALeaseOnceAndNoAncestryIsNeeded(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	nonce, err := listeners(store).issueNonce(session.ID, key)
	if err != nil || !validCallID(nonce) {
		t.Fatalf("issue: %q %v", nonce, err)
	}
	// This client has no ancestry proof: with no client process above the caller the code still works.
	callerUnder(t, nil)
	lease, err := acquireByNonce(store, session, nonce)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	if lease.actor != session.ID || lease.gen != session.Generation || !strings.HasPrefix(lease.key, CallProofPrefix) {
		t.Fatalf("the lease is not for this chat and its proof: %+v", lease)
	}
	if err := lease.Arm(listenSocket(t)); err != nil {
		t.Fatalf("a lease with a proof must arm: %v", err)
	}
	// The code was used once.
	if _, err := acquireByNonce(store, session, nonce); err == nil {
		t.Fatal("a used start code worked again")
	}
}

func TestAWrongStartCodeDoesNotUseTheOfferUp(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	nonce, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	for name, wrong := range map[string]string{"another code": newID(), "empty": "", "too long": strings.Repeat("a", 300), "control character": "a\nb", "the hash itself": nonceHash(nonce)} {
		if lease, err := acquireByNonce(store, session, wrong); err == nil {
			lease.Close(nil)
			t.Fatalf("%s: a wrong start code gave a lease", name)
		}
	}
	lease, err := acquireByNonce(store, session, nonce)
	if err != nil {
		t.Fatalf("the offer was used up by wrong codes: %v", err)
	}
	lease.Close(nil)
}

func TestAnOfferWithAStartCodeIsNotForTheConversationPathAndTheOtherWayRound(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	nonce, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	if lease, err := acquireByConversation(store, session); err == nil || err.Error() != errStartCodeNeeded.Error() {
		if err == nil {
			lease.Close(nil)
		}
		t.Fatalf("the conversation path took an offer that needs its code: %v", err)
	}
	// It did not use the offer up.
	lease, err := acquireByNonce(store, session, nonce)
	if err != nil {
		t.Fatalf("the offer was used up by the conversation path: %v", err)
	}
	lease.Close(nil)

	// And an offer without a code is not for the code path; it stays for the conversation path.
	offerFor(t, store, session)
	if lease, err := acquireByNonce(store, session, nonce); err == nil {
		lease.Close(nil)
		t.Fatal("the code path took an offer that has no code")
	}
	lease, err = acquireByConversation(store, session)
	if err != nil {
		t.Fatalf("the offer without a code was used up by the code path: %v", err)
	}
	lease.Close(nil)
}

func TestAStartCodeIsIssuedOnlyToAChatThatProvesItself(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	if _, err := listeners(store).issueNonce(session.ID, "wrong-"+key); err == nil {
		t.Fatal("a start code was issued for a wrong capability")
	}
	if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err == nil {
		t.Fatal("a refused issue left an offer")
	}
	codex := codexSession(t, store) // a client that takes no listener
	_, codexKey, _ := store.Register("codex", newID(), "/workspace", nil)
	if _, err := listeners(store).issueNonce(codex.ID, codexKey); err == nil {
		t.Fatal("a start code was issued for a client that takes no listener")
	}
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := listeners(store).issueNonce(session.ID, key); err == nil {
		t.Fatal("a start code was issued for a retired chat")
	}
}

func TestAChatWithNoRecordedProcessGetsNoStartCode(t *testing.T) {
	store := callStore(t)
	session, key, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	callerUnder(t, nil)
	current, _ := store.session(session.ID)
	if current.Owner != nil {
		t.Skip("the fixture chat has an owner")
	}
	if _, err := listeners(store).issueNonce(session.ID, key); err == nil {
		t.Fatal("a start code was issued for a chat with no recorded process")
	}
}

func TestANewStartCodeReplacesTheOldOneAndTheCodeIsNeverStored(t *testing.T) {
	store := callStore(t)
	session, key := keyedSession(t, store)
	first, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := listeners(store).issueNonce(session.ID, key)
	if err != nil || second == first {
		t.Fatalf("second issue: %q %v", second, err)
	}
	raw, err := os.ReadFile(listenOfferPath(store.dir, session.ID))
	if err != nil || bytes.Contains(raw, []byte(first)) || bytes.Contains(raw, []byte(second)) || !bytes.Contains(raw, []byte(nonceHash(second))) {
		t.Fatalf("the offer file holds a code, or not the hash of the newest: %s", raw)
	}
	if lease, err := acquireByNonce(store, session, first); err == nil {
		lease.Close(nil)
		t.Fatal("the replaced start code still worked")
	}
	lease, err := acquireByNonce(store, session, second)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close(nil)
}

func TestAnExpiredOrReRegisteredChatsStartCodeIsRefused(t *testing.T) {
	store := callStore(t)
	session, _ := keyedSession(t, store)
	const code = "00000000-0000-4000-8000-0000000000aa"
	record := offerOf(session, callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)})
	record.SecretHash = nonceHash(code)
	plantOffer(t, store, session.ID, record)
	if lease, err := acquireByNonce(store, session, code); err == nil {
		lease.Close(nil)
		t.Fatal("an expired offer was taken")
	}
	record = offerOf(session, callRecord{Actor: session.ID, Generation: "another-generation", ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)})
	record.SecretHash = nonceHash(code)
	plantOffer(t, store, session.ID, record)
	if lease, err := acquireByNonce(store, session, code); err == nil {
		lease.Close(nil)
		t.Fatal("an offer of an older registration was taken")
	}
}

// The code reaches no log line and no error text, whether it is right or wrong.
func TestTheStartCodeIsNeverLoggedOrInAnError(t *testing.T) {
	store := callStore(t)
	var logged bytes.Buffer
	store.logger = slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	session, key := keyedSession(t, store)
	nonce, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	wrong := newID()
	var texts []string
	for _, code := range []string{wrong, nonce, nonce} { // wrong, right, used
		lease, err := acquireByNonce(store, session, code)
		if err != nil {
			texts = append(texts, err.Error())
			continue
		}
		lease.Close(nil)
	}
	for _, text := range append(texts, logged.String()) {
		if strings.Contains(text, nonce) || strings.Contains(text, wrong) {
			t.Fatalf("a start code is in a log line or an error: %q", text)
		}
	}
}

// An offer of the old path encodes as it always did: no new key.
func TestAnOfferWithoutACodeHasNoSecretHashInItsFile(t *testing.T) {
	store := callStore(t)
	session, _ := keyedSession(t, store)
	offerFor(t, store, session)
	raw, err := os.ReadFile(listenOfferPath(store.dir, session.ID))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, found := fields["secret_hash"]; found {
		t.Fatalf("an offer of the old path holds a secret hash: %s", raw)
	}
}

// The hook asks for a start code for its own chat only: a live chat gets one that works; a retired chat, a chat
// that is not known and a hook with no chat get none.
func TestTheHookOffersAStartCodeOnlyForItsOwnLiveChat(t *testing.T) {
	store := callStore(t)
	session, _ := keyedSession(t, store)
	host := cursorHost(store, session.ID, "PostToolUse")
	code, err := host.OfferListenNonce()
	if err != nil || !validCallID(code) {
		t.Fatalf("offer: %q %v", code, err)
	}
	lease, err := acquireByNonce(store, session, code)
	if err != nil {
		t.Fatalf("the code of the hook's offer did not work: %v", err)
	}
	lease.Close(nil)
	if _, err := cursorHost(store, "cursor:"+newID(), "PostToolUse").OfferListenNonce(); err == nil {
		t.Fatal("a chat that is not known got a start code")
	}
	if _, err := cursorHost(store, "", "PostToolUse").OfferListenNonce(); err == nil {
		t.Fatal("a hook with no chat got a start code")
	}
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := host.OfferListenNonce(); err == nil {
		t.Fatal("a retired chat got a start code from its hook")
	}
}
