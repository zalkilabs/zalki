package bus

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A slow predecessor cannot spend the next code on a timeout. The same
// command works once when the original lock is released.
func TestBusyListenerLeavesItsCodeForAnotherAttempt(t *testing.T) {
	handoffTimes(t, 100*time.Millisecond)
	s, session, key, previous := holder(t, false)
	code, err := listeners(s).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	path := listenOfferPath(s.dir, session.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := acquireByNonce(s, session, code); l != nil || !errors.Is(err, agent.ErrHandoffPending) {
		t.Fatal("the pending handoff did not time out with the previous lock held", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("waiting for the lock spent or replaced the code")
	}
	previous.Close(nil)
	const n = 2
	type result struct {
		lease *Lease
		err   error
	}
	start := make(chan struct{})
	done := make(chan result, n)
	for range n {
		go func() {
			<-start
			l, err := acquireByNonce(s, session, code)
			done <- result{l, err}
		}()
	}
	close(start)
	winners := 0
	for range n {
		r := <-done
		if r.lease != nil {
			winners++
			r.lease.Close(nil)
		} else if r.err == nil {
			t.Fatal("an unsuccessful start reported success")
		}
	}
	if winners != 1 {
		t.Fatal("the unspent code did not give the lock to exactly one helper")
	}
}

func TestListenerRechecksTheOfferAfterGettingTheLock(t *testing.T) {
	s := callStore(t)
	session, key := keyedSession(t, s)
	old, err := listeners(s).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	o, err := peekListenOffer(s, session.ID)
	if err != nil || !nonceMatches(o, old) {
		t.Fatal("the initial offer was missing")
	}
	fresh, err := listeners(s).issueNonce(session.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	if l, err := listeners(s).leaseFromOffer(session.ID, o); l != nil || model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("a start that saw the old offer used the replacement", err)
	}
	l, err := acquireByNonce(s, session, fresh)
	if err != nil {
		t.Fatal("rechecking the old offer spent the replacement", err)
	}
	l.Close(nil)
}
