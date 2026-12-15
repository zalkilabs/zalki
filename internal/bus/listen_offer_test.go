package bus

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// cursorSession registers a chat of a client that takes a listener. Its client
// process is this test process, and the code under test runs under it too.
func cursorSession(t *testing.T, store Store) model.Session {
	t.Helper()
	session, _, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	owner := thisProcess(t)
	callerUnder(t, &owner)
	return ownedBy(t, store, session, owner)
}

// callerUnder makes the code under test look like it runs under the client
// process owner (nil: no client process above it).
func callerUnder(t *testing.T, owner *model.ProcessRef) {
	t.Helper()
	previous := observeCallerOwner
	observeCallerOwner = func(Store, string) *model.ProcessRef { return owner }
	t.Cleanup(func() { observeCallerOwner = previous })
}

func offerFor(t *testing.T, store Store, session model.Session) {
	t.Helper()
	if err := listeners(store).recordOffer(session.ID); err != nil {
		t.Fatal(err)
	}
}

func acquireByConversation(store Store, session model.Session) (*Lease, error) {
	return listeners(store).acquireByConversation("cursor", nativeOf(session))
}

// offerOf is a record for a chat, under this test process as its client.
func offerOf(session model.Session, record callRecord) listenOffer {
	if session.Owner != nil {
		return listenOffer{callRecord: record, OwnerPID: session.Owner.PID, OwnerStart: session.Owner.Start}
	}
	return listenOffer{callRecord: record}
}

func plantOffer(t *testing.T, store Store, actor string, record any) {
	t.Helper()
	dir := filepath.Join(store.dir, listenOffersDir)
	if err := privateDir(dir); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(listenOfferPath(store.dir, actor), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAnOfferGivesALeaseWithoutACapability(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	if !strings.HasPrefix(lease.key, CallProofPrefix) || lease.actor != session.ID || lease.gen != session.Generation {
		t.Fatalf("the lease is not for this chat and its proof: %+v", lease)
	}
	if err := lease.Arm(listenSocket(t)); err != nil {
		t.Fatalf("a lease with a proof must be able to arm: %v", err)
	}
	if _, err := lease.ValidateDelivery("not-a-message"); err == nil {
		t.Fatal("validation of an unknown message passed")
	}
}

func TestTheProofOfALeaseEndsWithTheLease(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	proof := lease.key
	if _, err := store.authenticate(session.ID, proof); err != nil {
		t.Fatalf("the open lease must prove its chat: %v", err)
	}
	lease.Close(nil)
	if _, err := store.authenticate(session.ID, proof); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("the proof outlived its lease: %v", err)
	}
	lease.Close(nil) // closing twice is fine
}

func TestAnOfferIsTakenOnce(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	first, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	first.Close(nil)
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "no offer") {
		t.Fatalf("a second take of one offer: %v", err)
	}
	if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); !os.IsNotExist(err) {
		t.Fatal("the offer file was left after it was taken")
	}
}

func TestAnOfferIsForOneChatOnly(t *testing.T) {
	store := callStore(t)
	first, other := cursorSession(t, store), cursorSession(t, store)
	offerFor(t, store, first)
	if _, err := acquireByConversation(store, other); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("another chat took the offer: %v", err)
	}
	// A record that names another chat is refused at the first chat's own path.
	plantOffer(t, store, first.ID, offerOf(first, callRecord{Actor: other.ID, Generation: other.Generation, ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}))
	if _, err := acquireByConversation(store, first); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "another chat") {
		t.Fatalf("an offer that names another chat was taken: %v", err)
	}
}

func TestAnOfferEndsWhenTheChatRegistersAgain(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	err := store.locked(func() error {
		current, err := store.session(session.ID)
		if err != nil {
			return err
		}
		current.Generation = newID()
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "registered again") {
		t.Fatalf("an offer of an older registration was taken: %v", err)
	}
}

func TestALeaseFencedByANewRegistrationCannotArm(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	err = store.locked(func() error {
		current, err := store.session(session.ID)
		if err != nil {
			return err
		}
		current.Generation = newID()
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Arm(listenSocket(t)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a lease of an older registration armed: %v", err)
	}
}

func TestAnOfferIsRefusedForARetiredChat(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnavailable {
		t.Fatalf("a retired chat took a listener: %v", err)
	}
	if err := listeners(store).recordOffer(session.ID); model.ErrorCodeOf(err) != model.CodeUnavailable {
		t.Fatalf("a retired chat was offered a listener: %v", err)
	}
}

func TestAnOfferExpires(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	record := callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)}
	plantOffer(t, store, session.ID, offerOf(session, record))
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("an expired offer was taken: %v", err)
	}
}

func TestAnOfferLivesNoLongerThanTheTimeToLiveAfterItWasWritten(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	record := callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)}
	plantOffer(t, store, session.ID, offerOf(session, record))
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("an offer with a later expiry than its file allows was taken: %v", err)
	}
}

func TestOnlyAClientWithAListenerGetsAnOffer(t *testing.T) {
	store := callStore(t)
	codex := codexSession(t, store)
	if err := listeners(store).recordOffer(codex.ID); model.ErrorCodeOf(err) != model.CodeInvalidInput {
		t.Fatalf("a client without a listener was offered one: %v", err)
	}
	plantOffer(t, store, codex.ID, offerOf(codex, callRecord{Actor: codex.ID, Generation: codex.Generation, ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}))
	if _, err := listeners(store).acquireByConversation("codex", nativeOf(codex)); model.ErrorCodeOf(err) != model.CodeInvalidInput {
		t.Fatalf("a client without a listener took one: %v", err)
	}
	if err := listeners(store).recordOffer("cursor:" + newID()); err == nil {
		t.Fatal("an unknown chat was offered a listener")
	}
}

func TestABadConversationIdIsRefused(t *testing.T) {
	store := callStore(t)
	for _, id := range []string{"", "a\nb", strings.Repeat("x", maxCallIDBytes+1)} {
		if _, err := listeners(store).acquireByConversation("cursor", id); model.ErrorCodeOf(err) != model.CodeInvalidInput {
			t.Fatalf("conversation id %q: %v", id, err)
		}
	}
}

func TestASecondListenerIsRefusedAndKeepsOnlyOneProof(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	first, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close(nil) })
	offerFor(t, store, session)
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatalf("two listeners for one chat: %v", err)
	}
	store.grants.mu.Lock()
	open := len(store.grants.active)
	store.grants.mu.Unlock()
	if open != 1 {
		t.Fatalf("a refused lease left a proof behind: %d proofs", open)
	}
}

func TestAnOfferFileIsPrivateAndTheFolderIsBounded(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	offerFor(t, store, session)
	info, err := os.Stat(listenOfferPath(store.dir, session.ID))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("offer file %v %v", info, err)
	}
	// Chats of different client processes: the per-process limit does not apply,
	// so the limit for the whole folder does.
	base := *session.Owner
	for i := range maxListenOffers + 6 {
		owner := model.ProcessRef{PID: base.PID, Start: base.Start + "-" + strconv.Itoa(i), Role: "client"}
		chat, _, err := store.Register("cursor", newID(), "/workspace", nil)
		if err != nil {
			t.Fatal(err)
		}
		ownedBy(t, store, chat, owner)
		callerUnder(t, &owner)
		offerFor(t, store, chat)
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, listenOffersDir))
	if err != nil || len(entries) > maxListenOffers {
		t.Fatalf("%d offer files, limit %d (%v)", len(entries), maxListenOffers, err)
	}
}

func TestAnOfferComesOnlyFromAHookUnderTheChatsOwner(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	owner := *session.Owner
	other := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}
	for name, caller := range map[string]*model.ProcessRef{"no client above the hook": nil, "another client process": &other} {
		callerUnder(t, caller)
		if err := listeners(store).recordOffer(session.ID); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("%s: an offer was recorded: %v", name, err)
		}
		if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err == nil {
			t.Fatalf("%s: an offer file was left", name)
		}
	}
	callerUnder(t, &owner)
	if err := listeners(store).recordOffer(session.ID); err != nil {
		t.Fatalf("the chat's own client process was refused: %v", err)
	}
}

func TestAChatWithoutAnOwnerGetsNoOffer(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	err := store.locked(func() error {
		current, err := store.session(session.ID)
		if err != nil {
			return err
		}
		current.Owner = nil
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := listeners(store).recordOffer(session.ID); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a chat with no owner was offered a listener: %v", err)
	}
	// A planted offer is no use either: with no recorded owner nothing matches it.
	owner := thisProcess(t)
	plantOffer(t, store, session.ID, listenOffer{callRecord: callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}, OwnerPID: owner.PID, OwnerStart: owner.Start})
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a chat with no owner took a listener: %v", err)
	}
}

func TestTheListenerMustSitUnderTheOwnerAndTheOfferSurvivesAWrongOne(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	owner := *session.Owner
	offerFor(t, store, session)
	other := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}
	for name, caller := range map[string]*model.ProcessRef{"no client above the helper": nil, "another client process": &other} {
		callerUnder(t, caller)
		if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("%s: a lease was given: %v", name, err)
		}
		if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err != nil {
			t.Fatalf("%s: the wrong helper used the offer up", name)
		}
	}
	callerUnder(t, &owner)
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatalf("the right helper could not take the kept offer: %v", err)
	}
	lease.Close(nil)
}

func TestAnOfferOfAnotherOwnerIsRefused(t *testing.T) {
	store := callStore(t)
	session := cursorSession(t, store)
	owner := *session.Owner
	// The offer names a process other than the one the chat is recorded under, as
	// after a restart of the client with the same conversation.
	plantOffer(t, store, session.ID, listenOffer{callRecord: callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}, OwnerPID: owner.PID, OwnerStart: owner.Start + "-old"})
	if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("an offer of another owner was taken: %v", err)
	}
}

// The proof stands for a capability only in memory: no file in the state folder,
// no log line and no error names it.
func TestTheProofOfALeaseIsNeverWrittenAnywhere(t *testing.T) {
	var logged strings.Builder
	registry, err := agent.NewRegistry(callCodexStub{}, callClaudeStub{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	store := StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry), WithLogger(logger))
	session := cursorSession(t, store)
	offerFor(t, store, session)
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Arm(listenSocket(t)); err != nil {
		t.Fatal(err)
	}
	proof := lease.key
	_, offerErr := acquireByConversation(store, session) // refused: no offer, and the lease is live
	if offerErr == nil || strings.Contains(offerErr.Error(), proof) {
		t.Fatalf("the refusal is missing or names the proof: %v", offerErr)
	}
	lease.Close(nil)
	if strings.Contains(logged.String(), proof) || logged.Len() == 0 {
		t.Fatalf("the log names the proof or is empty (%d bytes)", logged.Len())
	}
	found := 0
	err = filepath.WalkDir(store.dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || strings.Contains(path, proof) {
			return errors.Join(err, errors.New("a path names the proof: "+path))
		}
		if entry.Type().IsRegular() {
			raw, readErr := os.ReadFile(path)
			if readErr == nil && strings.Contains(string(raw), proof) {
				found++
			}
		}
		return nil
	})
	if err != nil || found != 0 {
		t.Fatalf("the proof is on disk in %d files: %v", found, err)
	}
}

func openProofs(store Store) int {
	store.grants.mu.Lock()
	defer store.grants.mu.Unlock()
	return len(store.grants.active)
}

// A take that is refused after the offer was read leaves no proof behind.
func TestARefusedTakeLeavesNoProofBehind(t *testing.T) {
	for name, setup := range map[string]func(*testing.T, Store, model.Session){
		"the chat registered again": func(t *testing.T, store Store, session model.Session) {
			t.Helper()
			err := store.locked(func() error {
				current, err := store.session(session.ID)
				if err != nil {
					return err
				}
				current.Generation = newID()
				return store.saveSession(current)
			})
			if err != nil {
				t.Fatal(err)
			}
		},
		"the offer names another owner": func(t *testing.T, store Store, session model.Session) {
			t.Helper()
			plantOffer(t, store, session.ID, listenOffer{callRecord: callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}, OwnerPID: session.Owner.PID, OwnerStart: session.Owner.Start + "-old"})
		},
		"the chat was retired": func(t *testing.T, store Store, session model.Session) {
			t.Helper()
			if err := store.Update(session.ID, model.StateRetired, true); err != nil {
				t.Fatal(err)
			}
		},
	} {
		store := callStore(t)
		session := cursorSession(t, store)
		offerFor(t, store, session)
		setup(t, store, session)
		if lease, err := acquireByConversation(store, session); err == nil {
			lease.Close(nil)
			t.Fatalf("%s: a lease was given", name)
		}
		if open := openProofs(store); open != 0 {
			t.Fatalf("%s: %d proofs were left behind", name, open)
		}
	}
}

// A renewed offer replaces the chat's own file; it never pushes another chat's
// offer out, not even when the folder is full, and a new one at the limit does.
func TestARenewedOfferNeverPushesAnotherOut(t *testing.T) {
	store := callStore(t)
	first := cursorSession(t, store)
	offerFor(t, store, first)
	base := *first.Owner
	var last model.Session
	var lastOwner model.ProcessRef
	for i := 1; i < maxListenOffers; i++ {
		lastOwner = model.ProcessRef{PID: base.PID, Start: base.Start + "-" + strconv.Itoa(i), Role: "client"}
		chat, _, err := store.Register("cursor", newID(), "/workspace", nil)
		if err != nil {
			t.Fatal(err)
		}
		last = ownedBy(t, store, chat, lastOwner)
		callerUnder(t, &lastOwner)
		offerFor(t, store, last)
	}
	dir := filepath.Join(store.dir, listenOffersDir)
	before, err := os.ReadDir(dir)
	if err != nil || len(before) != maxListenOffers {
		t.Fatalf("%d offers, want a full folder of %d (%v)", len(before), maxListenOffers, err)
	}
	// The newest chat renews its offer. The oldest file in the folder is another
	// chat's, and it must stay: the renewal replaces the newest chat's own file.
	offerFor(t, store, last)
	after, err := os.ReadDir(dir)
	if err != nil || len(after) != maxListenOffers {
		t.Fatalf("%d offers after a renewal, want %d (%v)", len(after), maxListenOffers, err)
	}
	for i := range before {
		if before[i].Name() != after[i].Name() {
			t.Fatalf("a renewal changed the set of offers: %s -> %s", before[i].Name(), after[i].Name())
		}
	}
}

// The per-process limit leaves a chat's own renewed offer alone too.
func TestARenewedOfferOfAFullProcessKeepsTheOthers(t *testing.T) {
	store := callStore(t)
	chats := make([]model.Session, 0, maxOffersPerOwner)
	for range maxOffersPerOwner {
		chat := cursorSession(t, store)
		offerFor(t, store, chat)
		chats = append(chats, chat)
	}
	offerFor(t, store, chats[len(chats)-1]) // renewed: nothing is pushed out
	for _, chat := range chats {
		if _, err := os.Stat(listenOfferPath(store.dir, chat.ID)); err != nil {
			t.Fatalf("the offer of %s was pushed out by a renewal", chat.ID)
		}
	}
}
