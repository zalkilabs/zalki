package bus

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// screenCursorStub is a client that keeps several chats in one process and
// shows one of them.
type screenCursorStub struct{ stubCursorAdapter }

func (screenCursorStub) Descriptor() agent.AdapterDescriptor {
	d := stubCursorAdapter{}.Descriptor()
	d.Lifecycle.TracksActiveChat = true
	return d
}

func screenStore(t *testing.T) Store {
	t.Helper()
	registry, err := agent.NewRegistry(screenCursorStub{}, stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	return StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
}

// ownedBy records an owner process on a chat.
func ownedBy(t *testing.T, store Store, session model.Session, owner model.ProcessRef) model.Session {
	t.Helper()
	err := store.locked(func() error {
		current, err := store.session(session.ID)
		if err != nil {
			return err
		}
		current.Owner = &owner
		session = current
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// hookOf records the chat of a hook that runs under the client process owner.
func hookOf(t *testing.T, store Store, owner model.ProcessRef, session model.Session, event string) {
	t.Helper()
	callerUnder(t, &owner)
	recordActiveChat(store, "cursor", session.ID, event)
}

func thisProcess(t *testing.T) model.ProcessRef {
	t.Helper()
	info, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Skipf("cannot read this process: %v", err)
	}
	return model.ProcessRef{PID: info.PID, Start: info.Start, Role: "client"}
}

func TestOnlyTheLatestStartedOrActiveChatIsOnScreen(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	a, b := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), owner)
	if store.IsActiveChat(a.ID) || store.IsActiveChat(b.ID) {
		t.Fatal("a chat was on screen before any hook")
	}
	hookOf(t, store, owner, a, "SessionStart")
	if !store.IsActiveChat(a.ID) || store.IsActiveChat(b.ID) {
		t.Fatal("the started chat is not the one on screen")
	}
	hookOf(t, store, owner, b, "Activity")
	if store.IsActiveChat(a.ID) || !store.IsActiveChat(b.ID) {
		t.Fatal("the chat of the latest model call is not the one on screen")
	}
}

func TestALateStopOrAnotherEventDoesNotMoveTheScreen(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	a, b := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), owner)
	hookOf(t, store, owner, b, "Activity")
	for _, event := range []string{"Stop", "Interrupt", "UserPromptSubmit", "PostToolUse", "SessionEnd", ""} {
		hookOf(t, store, owner, a, event)
		if store.IsActiveChat(a.ID) || !store.IsActiveChat(b.ID) {
			t.Fatalf("event %q moved the screen", event)
		}
	}
}

func TestChatsOfAnotherProcessAreNotOnScreenBecauseOfThisOne(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	other := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}
	a, b := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), other)
	hookOf(t, store, owner, a, "Activity")
	if !store.IsActiveChat(a.ID) || store.IsActiveChat(b.ID) {
		t.Fatal("a chat of a process with the same id and another start time shared the record")
	}
}

func TestNoRecordWithoutAnOwnerOrForAClientThatDoesNotAskForOne(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	free, _, err := store.Register("cursor", newID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	hookOf(t, store, owner, free, "Activity")
	if store.IsActiveChat(free.ID) {
		t.Fatal("a chat without an owner process was put on screen")
	}
	codex := ownedBy(t, store, codexSession(t, store), owner)
	callerUnder(t, &owner)
	recordActiveChat(store, "codex", codex.ID, "Activity")
	if store.IsActiveChat(codex.ID) {
		t.Fatal("a client that does not track its screen got a record")
	}
	if _, err := os.Stat(filepath.Join(store.dir, ownerRecordsDir)); err == nil {
		entries, _ := os.ReadDir(filepath.Join(store.dir, ownerRecordsDir))
		if len(entries) != 0 {
			t.Fatalf("%d owner records were written for those chats", len(entries))
		}
	}
}

func TestABadOwnerRecordIsNotTrusted(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	a := ownedBy(t, store, cursorSession(t, store), owner)
	hookOf(t, store, owner, a, "Activity")
	path := ownerRecordPath(store.dir, "cursor", owner)
	for _, raw := range []string{`{"active":"` + a.ID + `","at":"x","extra":1}`, `{"active":"` + a.ID + `"} {"x":1}`, `not json`, ``} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if store.IsActiveChat(a.ID) {
			t.Fatalf("record %q was trusted", raw)
		}
	}
}

func TestTheHookPathRecordsTheChatOnScreen(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	a, b := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), owner)
	callerUnder(t, &owner)
	for _, test := range []struct {
		session model.Session
		event   string
		screen  string
	}{
		{a, "Activity", a.ID}, {b, "SessionStart", b.ID}, {a, "Stop", b.ID},
	} {
		input := agent.HookInput{Event: test.event, SessionID: nativeOf(test.session)}
		if _, err := prepareLifecycleHook(store, "cursor", test.session.ID, input, &hookTrace{}); err != nil {
			t.Fatal(err)
		}
		if !store.IsActiveChat(test.screen) {
			t.Fatalf("after %s of %s the chat on screen is not %s", test.event, test.session.ID, test.screen)
		}
	}
}

func TestPruneRemovesTheRecordsOfOwnersThatExited(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	gone := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-exited", Role: "client"}
	live, dead := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), gone)
	hookOf(t, store, owner, live, "Activity")
	hookOf(t, store, gone, dead, "Activity")
	dir := filepath.Join(store.dir, ownerRecordsDir)
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("%d records before the sweep, want 2", len(entries))
	}
	deleteStaleOwnerRecords(store, []model.Session{live, dead})
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != filepath.Base(ownerRecordPath(store.dir, "cursor", owner)) {
		t.Fatalf("the sweep kept %d records and not the live owner's", len(entries))
	}
	if !store.IsActiveChat(live.ID) {
		t.Fatal("the sweep removed the record of a live owner")
	}
}

func TestTheOwnerRecordFolderIsBounded(t *testing.T) {
	store := screenStore(t)
	base := thisProcess(t)
	for i := range maxOwnerRecords + 6 {
		owner := model.ProcessRef{PID: base.PID, Start: base.Start + time.Duration(i).String(), Role: "client"}
		session := ownedBy(t, store, cursorSession(t, store), owner)
		hookOf(t, store, owner, session, "Activity")
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, ownerRecordsDir))
	if err != nil || len(entries) > maxOwnerRecords {
		t.Fatalf("%d owner records, limit %d (%v)", len(entries), maxOwnerRecords, err)
	}
	info, err := os.Stat(filepath.Join(store.dir, ownerRecordsDir))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("owner folder %v %v", info, err)
	}
}

func TestPruneSweepsOwnerRecordsOnlyOutsideADryRun(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	gone := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-exited", Role: "client"}
	live, dead := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), gone)
	hookOf(t, store, owner, live, "Activity")
	hookOf(t, store, gone, dead, "Activity")
	count := func() int {
		entries, _ := os.ReadDir(filepath.Join(store.dir, ownerRecordsDir))
		return len(entries)
	}
	if _, err := store.Prune(true, nil); err != nil || count() != 2 {
		t.Fatalf("a dry run changed the owner records: %d, %v", count(), err)
	}
	if _, err := store.Prune(false, nil); err != nil || count() != 1 || !store.IsActiveChat(live.ID) {
		t.Fatalf("prune kept %d owner records or removed the live owner's: %v", count(), err)
	}
}

// A hook with no client process above it, or under another one, is not the chat's
// client and cannot move the screen (the shape of a forged hook).
func TestOnlyAHookUnderTheChatsOwnerMovesTheScreen(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	a, b := ownedBy(t, store, cursorSession(t, store), owner), ownedBy(t, store, cursorSession(t, store), owner)
	hookOf(t, store, owner, b, "Activity")
	other := model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}
	for name, caller := range map[string]*model.ProcessRef{"no client above the hook": nil, "another client process": &other} {
		callerUnder(t, caller)
		recordActiveChat(store, "cursor", a.ID, "Activity")
		if store.IsActiveChat(a.ID) || !store.IsActiveChat(b.ID) {
			t.Fatalf("%s: the screen moved", name)
		}
	}
}
