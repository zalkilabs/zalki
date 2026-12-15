package bus

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func takeover(quiet bool) func(model.SessionView) (agent.RecoveryDecision, error) {
	return func(v model.SessionView) (agent.RecoveryDecision, error) {
		return agent.RecoveryDecision{Recover: true, Takeover: true, Quiet: quiet, AdapterState: v.AdapterState}, nil
	}
}

// decide is a recovery policy that always gives the same decision.
func decide(d agent.RecoveryDecision) func(model.SessionView) (agent.RecoveryDecision, error) {
	return func(model.SessionView) (agent.RecoveryDecision, error) { return d, nil }
}

// takeoverOnce is a policy that takes over for its first claim and refuses every later one. The policy runs
// under the journal lock, one claim at a time.
func takeoverOnce() func(model.SessionView) (agent.RecoveryDecision, error) {
	permit := true
	return func(v model.SessionView) (agent.RecoveryDecision, error) {
		if permit {
			permit = false
			return agent.RecoveryDecision{Recover: true, Takeover: true, AdapterState: v.AdapterState}, nil
		}
		return agent.RecoveryDecision{Refused: true, AdapterState: v.AdapterState}, nil
	}
}

func claimWith(store Store, actor string, policy func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	return cursorHost(store, actor, "PostToolUse").ClaimRecovery(policy)
}

// The view that a policy gets says whether a listener holds the chat's lease; and a claim that the adapter
// marks as a takeover replaces the key and revokes that lease: the old key is void, the old lease no longer
// holds, and one warning line is written (none for a quiet decision).
func TestATakeoverReplacesTheKeyAndTheLeaseOfARunningListener(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		store := fixtureStore(t)
		var logged bytes.Buffer
		store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
		to, key := register(t, store, "cursor")
		lease := armedLease(t, store, to.ID, key)
		var running bool
		grant, err := claimWith(store, to.ID, func(v model.SessionView) (agent.RecoveryDecision, error) {
			running = v.ListenerRunning
			return takeover(quiet)(v)
		})
		if err != nil || grant.Capability == "" || !running {
			t.Fatalf("takeover: grant %v, listener seen as running %v, err %v", grant.Capability != "", running, err)
		}
		if lease.Held() {
			t.Fatal("the old lease still holds after the takeover")
		}
		if _, err := store.authenticate(to.ID, key); err == nil {
			t.Fatal("the old key still works")
		}
		if _, err := store.authenticate(to.ID, grant.Capability); err != nil {
			t.Fatal("the new key does not work", err)
		}
		warnings := strings.Count(logged.String(), `"msg":"identity.listener_taken_over"`)
		if (quiet && warnings != 0) || (!quiet && warnings != 1) || strings.Contains(logged.String(), grant.Capability) {
			t.Fatalf("quiet %v: %d takeover warnings, log %q", quiet, warnings, logged.String())
		}
	}
}

// Without the adapter's takeover a running listener is never replaced: not by a recovery, not by a refusal
// (which would store a count and warn: a program could flood the counters of a listening chat), and not by a
// takeover that is not a recovery.
func TestARunningListenerIsLeftAloneUnlessTheAdapterTakesOver(t *testing.T) {
	store := fixtureStore(t)
	var logged bytes.Buffer
	store.logger = slog.New(slog.NewJSONHandler(&logged, nil))
	to, key := register(t, store, "cursor")
	lease := armedLease(t, store, to.ID, key)
	before := sessionBytes(t, store, to.ID)
	for name, decision := range map[string]agent.RecoveryDecision{
		"recover without takeover":       {Recover: true},
		"refusal":                        {Refused: true, AdapterState: encodedCursorState(CursorListenerState{RecoveryAttempted: true})},
		"takeover that does not recover": {Takeover: true},
	} {
		grant, err := claimWith(store, to.ID, decide(decision))
		if err != nil || grant.Capability != "" {
			t.Fatalf("%s: grant %v err %v", name, grant.Capability != "", err)
		}
		if !bytes.Equal(before, sessionBytes(t, store, to.ID)) || !lease.Held() {
			t.Fatalf("%s changed the chat or its lease", name)
		}
	}
	if strings.Contains(logged.String(), "identity.claim_repeated") || strings.Contains(logged.String(), "listener_taken_over") {
		t.Fatalf("a claim that changed nothing wrote a warning: %q", logged.String())
	}
}

// A takeover lifts only the exclusion of a running listener: a retired chat, one that waits for a
// permission prompt and one whose process has ended stay excluded.
func TestATakeoverDoesNotLiftTheOtherExclusions(t *testing.T) {
	for _, state := range []model.SessionState{model.StateApproval, model.StateRetired} {
		store := fixtureStore(t)
		to, key := register(t, store, "cursor")
		armedLease(t, store, to.ID, key)
		if err := store.Update(to.ID, state, state == model.StateRetired); err != nil {
			t.Fatal(err)
		}
		if grant, err := claimWith(store, to.ID, takeover(false)); err != nil || grant.Capability != "" {
			t.Fatalf("a takeover reached a %s chat: %v", state, err)
		}
		if current, err := store.session(to.ID); err != nil || current.KeyHash != to.KeyHash {
			t.Fatalf("the key of a %s chat changed: %v", state, err)
		}
	}
	store := fixtureStore(t)
	to, key := register(t, store, "cursor")
	armedLease(t, store, to.ID, key)
	exitedOwner(t, store, to)
	if grant, err := claimWith(store, to.ID, takeover(false)); err != nil || grant.Capability != "" {
		t.Fatalf("a takeover reached a chat whose process ended: %v", err)
	}
}

// After a repair the new helper may meet the old helper's lock. With a lease recorded the holder is a healthy
// helper: the refusal is immediate. With none, the lock is tried again: a holder that never lets go gives the
// refusal that says the previous helper has not ended; one that lets go in time gives way.

// The wait is longer than the second a helper takes to notice that its lease was taken away.
func TestTheHandoffWaitIsLongerThanTheTimeAHelperTakesToNoticeARevokedLease(t *testing.T) {
	if handoffWait != 5*time.Second || handoffStep != 100*time.Millisecond {
		t.Fatalf("the wait is %s in steps of %s", handoffWait, handoffStep)
	}
}

// handoffTimes sets a short wait (one and a half seconds) and the given step for one test.
func handoffTimes(t *testing.T, step time.Duration) {
	t.Helper()
	savedWait, savedStep := handoffWait, handoffStep
	handoffWait, handoffStep = 1500*time.Millisecond, step
	t.Cleanup(func() { handoffWait, handoffStep = savedWait, savedStep })
}

// holder is a chat whose first helper holds the lock; armed says whether that helper recorded its lease.
func holder(t *testing.T, armed bool) (Store, model.Session, string, *Lease) {
	t.Helper()
	store := callStore(t)
	session, key := keyedSession(t, store)
	first := issueAndTake(t, store, session, key)
	if armed {
		if err := first.Arm(listenSocket(t)); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { first.Close(nil) })
	return store, session, key, first
}

func TestAHandoffToAHealthyHelperIsRefusedAtOnce(t *testing.T) {
	handoffTimes(t, time.Second) // a refusal that waited for one step would take this long
	store, session, key, _ := holder(t, true)
	code, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err = acquireByNonce(store, session, code)
	if model.ErrorCodeOf(err) != model.CodeConflict || errors.Is(err, agent.ErrHandoffPending) || time.Since(began) > 500*time.Millisecond {
		t.Fatalf("a healthy helper: %v after %s", err, time.Since(began))
	}
}

func TestAHandoffToAHolderThatNeverLetsGoGivesTheRefusalThatSaysSoAfterTheWait(t *testing.T) {
	handoffTimes(t, 100*time.Millisecond)
	store, session, key, _ := holder(t, false)
	code, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err = acquireByNonce(store, session, code)
	waited := time.Since(began)
	if !errors.Is(err, agent.ErrHandoffPending) || model.ErrorCodeOf(err) != model.CodeConflict || waited < handoffWait || waited > handoffWait+time.Second {
		t.Fatalf("a holder that never lets go: %v after %s", err, waited)
	}
}

// A helper that took the lease while another waited is a healthy one: the waiting one is refused plainly and quickly.
func TestAHandoffWhileAnotherHelperTakesTheLeaseIsRefusedPlainlyAndQuickly(t *testing.T) {
	handoffTimes(t, 400*time.Millisecond)
	store, session, key, first := holder(t, false)
	code, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	began := time.Now()
	go func() { _, err := acquireByNonce(store, session, code); waiting <- err }()
	time.Sleep(100 * time.Millisecond) // the waiting helper has taken its offer and waits for the lock
	next, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	first.Close(nil)
	second, err := acquireByNonce(store, session, next)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { second.Close(nil) })
	if err := second.Arm(listenSocket(t)); err != nil {
		t.Fatal(err)
	}
	err = <-waiting
	if model.ErrorCodeOf(err) != model.CodeConflict || errors.Is(err, agent.ErrHandoffPending) || time.Since(began) > time.Second {
		t.Fatalf("the waiting helper: %v after %s", err, time.Since(began))
	}
}

func TestAHandoffToAHolderThatLetsGoInTimeGivesWay(t *testing.T) {
	handoffTimes(t, 100*time.Millisecond)
	store, session, key, first := holder(t, false)
	code, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(600*time.Millisecond, func() { first.Close(nil) })
	began := time.Now()
	lease, err := acquireByNonce(store, session, code)
	if err != nil || time.Since(began) < 500*time.Millisecond {
		t.Fatalf("a holder that lets go: %v after %s", err, time.Since(began))
	}
	lease.Close(nil)
}

// issueAndTake issues a start code for the chat and takes the lease with it.
func issueAndTake(t *testing.T, store Store, session model.Session, key string) *Lease {
	t.Helper()
	code, err := listeners(store).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	callerUnder(t, nil)
	lease, err := acquireByNonce(store, session, code)
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

// Simultaneous repairs of a chat with a running listener: the permit is used once, so exactly one claim
// gets a key, and the key that was issued is the one that works.
func TestSimultaneousTakeoversIssueExactlyOneKey(t *testing.T) {
	store := fixtureStore(t)
	to, key := register(t, store, "cursor")
	armedLease(t, store, to.ID, key)
	policy := takeoverOnce()
	const claims = 12
	keys := make(chan string, claims)
	var group sync.WaitGroup
	for range claims {
		group.Add(1)
		go func() {
			defer group.Done()
			grant, err := claimWith(store, to.ID, policy)
			if err != nil {
				t.Error(err)
				return
			}
			if grant.Capability != "" {
				keys <- grant.Capability
			}
		}()
	}
	group.Wait()
	close(keys)
	var issued []string
	for k := range keys {
		issued = append(issued, k)
	}
	if len(issued) != 1 {
		t.Fatalf("%d claims got a key, want exactly one", len(issued))
	}
	if _, err := store.authenticate(to.ID, issued[0]); err != nil {
		t.Fatal("the key that was issued does not work", err)
	}
	if _, err := store.authenticate(to.ID, key); err == nil {
		t.Fatal("the old key still works")
	}
}
