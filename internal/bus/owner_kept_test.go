package bus

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// liveOwnerStub is a client that keeps its running owner process, like
// Antigravity: it takes a listener, shows one chat of its process, and its hooks
// never move a chat away from a process that still runs.
type liveOwnerStub struct{ stubCodexAdapter }

func (liveOwnerStub) Descriptor() agent.AdapterDescriptor {
	d := stubCodexAdapter{}.Descriptor()
	d.Lifecycle.KeepsLiveOwner, d.Lifecycle.TracksActiveChat = true, true
	return d
}

func (liveOwnerStub) ReceiveCapabilities(v model.Session) model.ReceiveCapabilities {
	c := stubCodexAdapter{}.ReceiveCapabilities(v)
	c.RequiresListener = true
	return c
}

func liveOwnerService(t *testing.T, adapter agent.Adapter) *Service {
	t.Helper()
	registry, err := agent.NewRegistry(adapter)
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Store: StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))}
}

// fireStart runs the start hook of the chat under the client process that
// observeCallerOwner reports.
func fireStart(t *testing.T, service *Service, chat string) error {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": chat, "cwd": "/work"})
	if err != nil {
		t.Fatal(err)
	}
	return service.Hook(t.Context(), "codex", bytes.NewReader(raw), &bytes.Buffer{})
}

func chatRecord(t *testing.T, store Store, chat string) model.Session {
	t.Helper()
	session, err := store.session("codex:" + chat)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// otherProcess is a client process that is not owner, and runs.
func otherProcess(owner model.ProcessRef) model.ProcessRef {
	return model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}
}

// A plain start hook of a chat in a running client process puts that chat on
// screen, and the start of a second chat of the same process moves the screen to it.
func TestAStartHookPutsItsChatOnScreen(t *testing.T) {
	service := liveOwnerService(t, liveOwnerStub{})
	store := service.Store
	owner := thisProcess(t)
	callerUnder(t, &owner)
	first, second := newID(), newID()
	if err := fireStart(t, service, first); err != nil {
		t.Fatal(err)
	}
	if !store.IsActiveChat("codex:" + first) {
		t.Fatal("the start hook did not put its chat on screen")
	}
	if err := fireStart(t, service, second); err != nil {
		t.Fatal(err)
	}
	if store.IsActiveChat("codex:"+first) || !store.IsActiveChat("codex:"+second) {
		t.Fatal("the start of a second chat did not move the screen to it")
	}
}

// A chat that lives in a running client process cannot be moved to another one
// by a forged hook, and a hook with no client process above it cannot register
// it again or clear its owner.
func TestAForgedHookCannotMoveAChatAwayFromItsRunningClientProcess(t *testing.T) {
	service := liveOwnerService(t, liveOwnerStub{})
	store := service.Store
	chat := newID()
	owner := thisProcess(t)
	callerUnder(t, &owner)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatal(err)
	}
	before := chatRecord(t, store, chat)
	if before.Owner == nil || !isOwnerProcess(before.Owner, &owner) {
		t.Fatalf("the chat is not recorded under its client process: %+v", before.Owner)
	}
	// The start hook puts its chat on screen, as a model call does.
	if !store.IsActiveChat(before.ID) {
		t.Fatal("the start hook did not record the chat as the one on screen")
	}
	for name, caller := range map[string]*model.ProcessRef{"another client process": ptr(otherProcess(owner)), "no client process above the hook": nil} {
		callerUnder(t, caller)
		forgedStartChangesNothing(t, service, name, before, owner)
	}
	// A prompt or activity hook from another client process keeps the owner too.
	callerUnder(t, ptr(otherProcess(owner)))
	for _, event := range []string{"UserPromptSubmit", "Activity"} {
		if _, err := prepareLifecycleHook(store, "codex", before.ID, agent.HookInput{Event: event, SessionID: chat}, &hookTrace{}); err != nil {
			t.Fatal(err)
		}
		if after := chatRecord(t, store, chat); !isOwnerProcess(after.Owner, &owner) {
			t.Fatalf("%s from another client process moved the owner to %+v", event, after.Owner)
		}
	}
	// The chat's own client process can still start it again, which is a new
	// registration of the same chat.
	callerUnder(t, &owner)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatalf("the chat's own client process was refused: %v", err)
	}
	if again := chatRecord(t, store, chat); again.Generation == before.Generation || !isOwnerProcess(again.Owner, &owner) {
		t.Fatalf("the start from the owner did not register the chat again: %+v", again)
	}
}

func ptr[T any](v T) *T { return &v }

// When the owner process has gone, the chat can move to the client process that
// resumes it. A hook with no client above it still does not clear what is left.
func TestAChatWhoseClientProcessHasGoneFollowsItsResumeAndKeepsItsRecordMeanwhile(t *testing.T) {
	service := liveOwnerService(t, liveOwnerStub{})
	store := service.Store
	chat := newID()
	live := thisProcess(t)
	callerUnder(t, &live)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatal(err)
	}
	gone := otherProcess(live)
	ownedBy(t, store, chatRecord(t, store, chat), gone) // the recorded owner is a process that has exited
	callerUnder(t, nil)
	if _, err := prepareLifecycleHook(store, "codex", "codex:"+chat, agent.HookInput{Event: "UserPromptSubmit", SessionID: chat}, &hookTrace{}); err != nil {
		t.Fatal(err)
	}
	if after := chatRecord(t, store, chat); !isOwnerProcess(after.Owner, &gone) {
		t.Fatalf("a hook with no client above it cleared the owner: %+v", after.Owner)
	}
	// A start with no client above it does not register the chat again either,
	// although the recorded owner has gone: the record stays as it was.
	recorded := chatRecord(t, store, chat)
	if err := fireStart(t, service, chat); err == nil {
		t.Fatal("a start with no client process above it registered a chat that has an owner")
	}
	if after := chatRecord(t, store, chat); after.Generation != recorded.Generation || !isOwnerProcess(after.Owner, &gone) {
		t.Fatalf("a refused start changed the chat: %+v", after)
	}
	callerUnder(t, &live)
	if _, err := prepareLifecycleHook(store, "codex", "codex:"+chat, agent.HookInput{Event: "UserPromptSubmit", SessionID: chat}, &hookTrace{}); err != nil {
		t.Fatal(err)
	}
	if after := chatRecord(t, store, chat); !isOwnerProcess(after.Owner, &live) {
		t.Fatalf("the resume in a new client process did not take the chat: %+v", after.Owner)
	}
}

// A client that does not declare the rule keeps its old behavior.
func TestAClientWithoutTheRuleStillFollowsItsLatestHook(t *testing.T) {
	service := liveOwnerService(t, stubCodexAdapter{})
	store := service.Store
	chat := newID()
	owner := thisProcess(t)
	callerUnder(t, &owner)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatal(err)
	}
	other := otherProcess(owner)
	callerUnder(t, &other)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatal(err)
	}
	if after := chatRecord(t, store, chat); !isOwnerProcess(after.Owner, &other) {
		t.Fatalf("the owner of a client without the rule: %+v", after.Owner)
	}
}

// One client process cannot use up the room that offers have for the others.
func TestOneClientProcessCannotCrowdOutTheOffersOfAnother(t *testing.T) {
	store := callStore(t)
	mine := cursorSession(t, store) // under this test process
	if err := listeners(store).recordOffer(mine.ID); err != nil {
		t.Fatal(err)
	}
	other := otherProcess(*mine.Owner)
	callerUnder(t, &other)
	for range 3 * maxOffersPerOwner {
		session, _, err := store.Register("cursor", newID(), "/workspace", nil)
		if err != nil {
			t.Fatal(err)
		}
		ownedBy(t, store, session, other)
		if err := listeners(store).recordOffer(session.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(listenOfferPath(store.dir, mine.ID)); err != nil {
		t.Fatal("the offer of a chat in another client process was crowded out")
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, listenOffersDir))
	if err != nil || len(entries) != maxOffersPerOwner+1 {
		t.Fatalf("%d offer files, want %d (%v)", len(entries), maxOffersPerOwner+1, err)
	}
}

// forgedStartChangesNothing checks that a start of the chat from the current
// caller is refused, leaves the chat as it was, and gives no offer or lease.
func forgedStartChangesNothing(t *testing.T, service *Service, name string, before model.Session, owner model.ProcessRef) {
	t.Helper()
	store, chat := service.Store, nativeOf(before)
	if err := fireStart(t, service, chat); err == nil {
		t.Fatalf("%s: a forged start was accepted", name)
	}
	after := chatRecord(t, store, chat)
	if after.Generation != before.Generation || !isOwnerProcess(after.Owner, &owner) || after.CWD != before.CWD {
		t.Fatalf("%s: the chat changed: %+v", name, after)
	}
	if err := listeners(store).recordOffer(before.ID); err == nil {
		t.Fatalf("%s: an offer was recorded for the chat", name)
	}
	if _, err := listeners(store).acquireByConversation("codex", chat); err == nil {
		t.Fatalf("%s: a lease was given", name)
	}
}

// A recorded owner that cannot be inspected counts as running: only proof of an
// exit lets a chat move to another client process. Process 1 is never read, so
// its liveness is unknown.
func TestAnOwnerThatCannotBeInspectedCountsAsRunning(t *testing.T) {
	service := liveOwnerService(t, liveOwnerStub{})
	store := service.Store
	chat := newID()
	live := thisProcess(t)
	callerUnder(t, &live)
	if err := fireStart(t, service, chat); err != nil {
		t.Fatal(err)
	}
	unknown := model.ProcessRef{PID: 1, Start: "start-of-process-one", Role: "client"}
	if got := processLiveness(&unknown); got != model.LivenessUnknown {
		t.Fatalf("the fixture owner is %s, not unknown", got)
	}
	before := ownedBy(t, store, chatRecord(t, store, chat), unknown)
	callerUnder(t, &live)
	if _, err := prepareLifecycleHook(store, "codex", before.ID, agent.HookInput{Event: "UserPromptSubmit", SessionID: chat}, &hookTrace{}); err != nil {
		t.Fatal(err)
	}
	if after := chatRecord(t, store, chat); !isOwnerProcess(after.Owner, &unknown) {
		t.Fatalf("a prompt moved a chat whose owner cannot be inspected: %+v", after.Owner)
	}
	if err := fireStart(t, service, chat); err == nil {
		t.Fatal("a start from another client process took a chat whose owner cannot be inspected")
	}
	if after := chatRecord(t, store, chat); after.Generation != before.Generation || !isOwnerProcess(after.Owner, &unknown) {
		t.Fatalf("a refused start changed the chat: %+v", after)
	}
}
