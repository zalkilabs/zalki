package bus

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func askOffer(store Store, session model.Session) bool {
	return hookRuntime{store: store, actor: session.ID, kind: session.Kind}.OfferListener().Offered
}

// A chat is asked in words once for each registration: not again while the offer
// is open, not after it ran out (a refusal or a failed start), and again when the
// chat registers again (it starts or is resumed). The one-use offer file itself
// is renewed quietly in the meantime, so a start by hand still works.
func TestAHookOffersTheHelperOncePerRegistration(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	offer := hookRuntime{store: store, actor: session.ID, kind: session.Kind}.OfferListener()
	if !offer.Offered || offer.StateDir != store.dir || offer.ConfigFile != store.configFile {
		t.Fatalf("offer %+v", offer)
	}
	if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err != nil {
		t.Fatal("the offer was announced but not left for the helper")
	}
	young := time.Now().Add(-time.Minute)
	path := listenOfferPath(store.dir, session.ID)
	if err := os.Chtimes(path, young, young); err != nil {
		t.Fatal(err)
	}
	if askOffer(store, session) {
		t.Fatal("an open offer was offered again")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("a later hook took the offer away")
	}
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
	if !askOffer(store, session) {
		t.Fatal("a chat that registered again was not offered the helper")
	}
	if askOffer(store, session) {
		t.Fatal("the new registration was offered twice")
	}
}

// The one-use offer itself is renewed without a word while no helper runs: after
// it ran out (here: older than its time limit) and after it was taken, a later
// hook leaves a new one, and the chat is not asked again.
func TestALaterHookRenewsTheOfferWithoutAWord(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	if !askOffer(store, session) {
		t.Fatal("the chat was not offered the helper")
	}
	path := listenOfferPath(store.dir, session.ID)
	old := time.Now().Add(-listenOfferTTL - time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if askOffer(store, session) {
		t.Fatal("an offer that ran out was offered again in the same registration")
	}
	if _, err := takeListenOffer(store, session.ID); err != nil {
		t.Fatalf("the offer that ran out was not renewed quietly: %v", err)
	}
	if askOffer(store, session) {
		t.Fatal("a chat whose offer was taken was offered again in the same registration")
	}
	if _, err := takeListenOffer(store, session.ID); err != nil {
		t.Fatalf("the offer that was taken was not renewed quietly: %v", err)
	}
}

// The record of a past offer has the same limits as the other records: it is
// private and bounded, and a bad one counts as "not offered".
func TestTheRecordOfAPastOfferIsBoundedAndNotTrustedWhenBad(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	if !askOffer(store, session) {
		t.Fatal("no offer")
	}
	info, err := os.Stat(offeredPath(store.dir, session.ID))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record %v %v", info, err)
	}
	if err := os.WriteFile(offeredPath(store.dir, session.ID), []byte(`{"generation":"`+session.Generation+`","extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(listenOfferPath(store.dir, session.ID)); err != nil {
		t.Fatal(err)
	}
	if !askOffer(store, session) {
		t.Fatal("a record with an extra field was believed")
	}
	for range maxOfferedFile + 4 {
		markOffered(store, "cursor:"+newID(), newID(), model.ProcessRef{PID: 1, Start: "s"})
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, offeredDir))
	if err != nil || len(entries) > maxOfferedFile {
		t.Fatalf("%d records, limit %d (%v)", len(entries), maxOfferedFile, err)
	}
}

func TestNoOfferWhileAHelperRunsOrForAChatThatCannotTakeOne(t *testing.T) {
	store := screenStore(t)
	lease, session, _ := armedOfferLease(t, store)
	if askOffer(store, session) {
		t.Fatal("a chat whose helper runs was offered a second one")
	}
	if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err == nil {
		t.Fatal("an offer was left for a chat whose helper runs")
	}
	lease.Close(nil)
	if !askOffer(store, session) {
		t.Fatal("a chat whose helper ended and was not offered one in this registration was not offered one")
	}
	if askOffer(store, session) {
		t.Fatal("it was offered twice in one registration")
	}
	other := screenStore(t)
	free, _, err := other.Register("cursor", newID(), "/workspace", nil) // no owner process recorded
	if err != nil {
		t.Fatal(err)
	}
	if askOffer(other, free) {
		t.Fatal("a chat with no client process was offered a helper")
	}
	codex := codexSession(t, other)
	if askOffer(other, codex) {
		t.Fatal("a client that takes no helper was offered one")
	}
}

func TestNoOfferForARetiredChatOrFromAnotherClientProcess(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	foreign := otherProcess(*session.Owner)
	callerUnder(t, &foreign)
	if askOffer(store, session) {
		t.Fatal("a hook under another client process was able to offer")
	}
	if _, err := os.Stat(offeredPath(store.dir, session.ID)); err == nil {
		t.Fatal("a refused offer was marked as made, so the chat would never be asked in words")
	}
	callerUnder(t, session.Owner)
	if !askOffer(store, session) {
		t.Fatal("a chat whose first offer was refused was not asked at its next hook")
	}
	if askOffer(store, session) {
		t.Fatal("the chat was asked twice in one registration")
	}
	if err := os.Remove(offeredPath(store.dir, session.ID)); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if askOffer(store, session) {
		t.Fatal("a retired chat was offered a helper")
	}
}

// list_agents says that a chat cannot be woken now when it is not the one on
// screen in its client process; the chat on screen says nothing.
func TestAChatThatIsNotOnScreenShowsIdleWakeFalse(t *testing.T) {
	store := screenStore(t)
	lease, session, owner := armedOfferLease(t, store)
	t.Cleanup(func() { lease.Close(nil) })
	rowOf := func() AgentInfo {
		rows, err := store.DiscoverFor("", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == session.ID {
				return row
			}
		}
		t.Fatal("the chat is not listed")
		return AgentInfo{}
	}
	hookOf(t, store, owner, session, "Activity")
	if row := rowOf(); row.IdleWake != nil {
		t.Fatalf("the chat on screen shows idle_wake %v", *row.IdleWake)
	}
	other := ownedBy(t, store, cursorSession(t, store), owner)
	hookOf(t, store, owner, other, "Activity")
	if row := rowOf(); row.IdleWake == nil || *row.IdleWake {
		t.Fatalf("a chat that is not on screen shows idle_wake %v", row.IdleWake)
	}
}
