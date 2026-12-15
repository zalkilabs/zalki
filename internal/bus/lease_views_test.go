package bus

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// armedOfferLease gives a chat of a client that tracks its screen a lease that
// was taken from an offer and armed.
func armedOfferLease(t *testing.T, store Store) (*Lease, model.Session, model.ProcessRef) {
	t.Helper()
	owner := thisProcess(t)
	session := ownedBy(t, store, cursorSession(t, store), owner)
	callerUnder(t, &owner)
	if err := listeners(store).recordOffer(session.ID); err != nil {
		t.Fatal(err)
	}
	lease, err := acquireByConversation(store, session)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	if err := lease.Arm(listenSocket(t)); err != nil {
		t.Fatal(err)
	}
	return lease, session, owner
}

func setState(t *testing.T, store Store, id string, state model.SessionState) {
	t.Helper()
	err := store.locked(func() error {
		current, err := store.session(id)
		if err != nil {
			return err
		}
		current.State = state
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestALeaseTellsWhetherItsChatIsOnScreen(t *testing.T) {
	store := screenStore(t)
	lease, session, owner := armedOfferLease(t, store)
	if lease.OnScreen() {
		t.Fatal("a chat with no hook is on screen")
	}
	hookOf(t, store, owner, session, "Activity")
	if !lease.OnScreen() {
		t.Fatal("the chat of the latest model call is not on screen")
	}
	other := ownedBy(t, store, cursorSession(t, store), owner)
	hookOf(t, store, owner, other, "Activity")
	if lease.OnScreen() {
		t.Fatal("a chat that another chat replaced is on screen")
	}
	hookOf(t, store, owner, session, "Activity")
	lease.Close(nil)
	if lease.OnScreen() {
		t.Fatal("a closed lease says its chat is on screen")
	}
}

func TestALeaseIsIdleOnlyWhileItsChatIsReady(t *testing.T) {
	store := screenStore(t)
	lease, session, _ := armedOfferLease(t, store)
	setState(t, store, session.ID, model.StateReady)
	if !lease.Idle() {
		t.Fatal("a ready chat is not idle")
	}
	for _, state := range []model.SessionState{model.StateBusy, model.StateApproval} {
		setState(t, store, session.ID, state)
		if lease.Idle() {
			t.Fatalf("a chat in state %s is idle", state)
		}
	}
	setState(t, store, session.ID, model.StateReady)
	if err := store.Update(session.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if lease.Idle() {
		t.Fatal("a retired chat is idle")
	}
}

func TestALeaseIsHeldUntilItIsClosedOrReplaced(t *testing.T) {
	store := screenStore(t)
	lease, session, _ := armedOfferLease(t, store)
	if !lease.Held() {
		t.Fatal("a fresh armed lease is not held")
	}
	err := store.locked(func() error {
		current, err := store.session(session.ID)
		if err != nil {
			return err
		}
		releaseListenerLease(&current)
		return store.saveSession(current)
	})
	if err != nil {
		t.Fatal(err)
	}
	if lease.Held() {
		t.Fatal("a lease that the session no longer records is held")
	}
	other, _, _ := armedOfferLease(t, screenStore(t))
	other.Close(nil)
	if other.Held() {
		t.Fatal("a closed lease is held")
	}
}

func TestWakeConfirmedMeansTheMessageWasTakenIntoAModelCall(t *testing.T) {
	store := screenStore(t)
	lease, session, _ := armedOfferLease(t, store)
	msg := newEventMessage(t, store, "body")
	msg.To, msg.TargetGeneration, msg.Status = session.ID, session.Generation, model.StatusPendingActivity
	saveLocked(t, store, msg)
	if lease.WakeConfirmed(msg.ID) {
		t.Fatal("a message that still waits is confirmed")
	}
	msg.Status = model.StatusContextEmitted
	saveLocked(t, store, msg)
	if !lease.WakeConfirmed(msg.ID) {
		t.Fatal("a message that a model call took is not confirmed")
	}
	msg.Status, msg.AcknowledgedAt = model.StatusPendingActivity, model.Timestamp()
	saveLocked(t, store, msg)
	if !lease.WakeConfirmed(msg.ID) {
		t.Fatal("an acknowledged message is not confirmed")
	}
	other := newEventMessage(t, store, "other")
	other.Status = model.StatusContextEmitted
	saveLocked(t, store, other)
	if lease.WakeConfirmed(other.ID) || lease.WakeConfirmed("no-such-message") {
		t.Fatal("a message of another recipient, or an unknown one, is confirmed")
	}
}

func TestCallerOwnerAndOwnerAliveAnswerForTheClientProcess(t *testing.T) {
	store := screenStore(t)
	owner := thisProcess(t)
	callerUnder(t, &owner)
	if got := store.CallerOwner("cursor"); got == nil || !isOwnerProcess(got, &owner) {
		t.Fatalf("caller owner %+v", got)
	}
	callerUnder(t, nil)
	if store.CallerOwner("cursor") != nil {
		t.Fatal("a caller with no client above it has an owner")
	}
	if !store.OwnerAlive(owner) {
		t.Fatal("the running process is not alive")
	}
	if store.OwnerAlive(model.ProcessRef{PID: owner.PID, Start: owner.Start + "-other", Role: "client"}) {
		t.Fatal("a process with another start time counts as the owner")
	}
}

// An owner that cannot be inspected counts as alive: only proof of an exit
// stops a helper. Process 1 is never read.
func TestAnOwnerThatCannotBeInspectedIsAlive(t *testing.T) {
	store := screenStore(t)
	if !store.OwnerAlive(model.ProcessRef{PID: 1, Start: "start-of-process-one", Role: "client"}) {
		t.Fatal("an owner that cannot be inspected counts as gone")
	}
	if !store.OwnerAlive(model.ProcessRef{PID: thisProcess(t).PID, Role: "client"}) {
		t.Fatal("an owner with no start time counts as gone")
	}
}
