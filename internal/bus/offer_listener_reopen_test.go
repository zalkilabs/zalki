package bus

import (
	"os"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// moveTo makes the chat run under another client process, as a chat that was
// closed and opened again does, and makes the hook run under that process.
func moveTo(t *testing.T, store Store, session model.Session, owner model.ProcessRef) model.Session {
	t.Helper()
	session = ownedBy(t, store, session, owner)
	callerUnder(t, &owner)
	return session
}

// A chat is asked in words once for each client process it runs under: a chat
// that was closed and opened again runs under a new process and is asked once
// more. A process that took over the pid of an earlier one has another start
// time, so it counts as new as well.
func TestAChatThatComesBackInANewClientProcessIsAskedOnce(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	if !askOffer(store, session) || askOffer(store, session) {
		t.Fatal("the first process was not asked exactly once")
	}
	reused := otherProcess(*session.Owner) // same pid, other start time
	session = moveTo(t, store, session, reused)
	if !askOffer(store, session) {
		t.Fatal("a process with the same pid and another start time was not asked")
	}
	if askOffer(store, session) {
		t.Fatal("the new process was asked twice")
	}
	next := model.ProcessRef{PID: reused.PID + 1, Start: reused.Start, Role: reused.Role}
	session = moveTo(t, store, session, next)
	if !askOffer(store, session) {
		t.Fatal("a process with another pid was not asked")
	}
	if askOffer(store, session) {
		t.Fatal("the next process was asked twice")
	}
}

// A refusal or a failed start stays quiet for the rest of that client process:
// the one-use offer ran out, later hooks renew it without a word. The chat is
// asked again only in a new process.
func TestARefusalLastsForTheClientProcessOnly(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	if !askOffer(store, session) {
		t.Fatal("no offer")
	}
	path := listenOfferPath(store.dir, session.ID)
	old := time.Now().Add(-listenOfferTTL - time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if askOffer(store, session) {
			t.Fatal("a chat that did not start the helper was asked again in the same process")
		}
	}
	session = moveTo(t, store, session, otherProcess(*session.Owner))
	if !askOffer(store, session) {
		t.Fatal("the chat was not asked in the new process")
	}
}

// A record that an earlier build wrote has the generation only. It never
// matches a recorded owner: the chat is asked exactly once more, then quiet.
func TestARecordWithoutAnOwnerAsksExactlyOnceMore(t *testing.T) {
	store := screenStore(t)
	session := cursorSession(t, store)
	if !askOffer(store, session) {
		t.Fatal("no offer")
	}
	if err := os.WriteFile(offeredPath(store.dir, session.ID), []byte(`{"generation":"`+session.Generation+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !askOffer(store, session) {
		t.Fatal("a record without owner fields was believed")
	}
	if askOffer(store, session) {
		t.Fatal("the chat was asked twice after the old record was replaced")
	}
}

// A chat with no recorded client process is not asked and leaves no record, so
// it is asked at its first hook that has one.
func TestAChatWithoutAClientProcessIsNeitherAskedNorMarked(t *testing.T) {
	store := screenStore(t)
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
	callerUnder(t, nil)
	if askOffer(store, session) {
		t.Fatal("a chat with no client process was asked")
	}
	if _, err := os.Stat(offeredPath(store.dir, session.ID)); err == nil {
		t.Fatal("a record was left for a chat that was not asked")
	}
	if _, err := os.Stat(listenOfferPath(store.dir, session.ID)); err == nil {
		t.Fatal("an offer was left for a chat with no client process")
	}
	owner := thisProcess(t)
	callerUnder(t, &owner)
	session = ownedBy(t, store, session, owner)
	if !askOffer(store, session) {
		t.Fatal("the chat was not asked once it had a client process")
	}
}
