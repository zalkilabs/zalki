package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// fakeLease stands for a core lease. It answers the questions of the wake policy
// from fields that a test changes while the helper runs.
type fakeLease struct {
	mu                   sync.Mutex
	gen                  string
	read                 map[string]bool
	onScreen, idle, held bool
	taken                map[string]bool
	armed                *model.Endpoint
	confirmed, closed    bool
	closeCause           error
	rejected, wakes      int
}

func newFakeLease() *fakeLease {
	return &fakeLease{gen: "g1", onScreen: true, idle: true, held: true, read: map[string]bool{}, taken: map[string]bool{}}
}

func (l *fakeLease) Generation() string { return l.gen }
func (l *fakeLease) Arm(e *model.Endpoint) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.armed = e
	return nil
}
func (l *fakeLease) Confirm(policy func(model.SessionView) (json.RawMessage, error)) error {
	next, err := policy(model.SessionView{})
	if next != nil {
		return errors.New("the helper must leave the adapter state alone")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.confirmed = true
	return err
}
func (l *fakeLease) ValidateDelivery(id string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id == "unknown" {
		return false, errors.New("hint does not refer to this recipient's pending message")
	}
	return l.read[id], nil
}
func (l *fakeLease) RejectHint(error)   { l.mu.Lock(); l.rejected++; l.mu.Unlock() }
func (l *fakeLease) WakeEmitted(string) { l.mu.Lock(); l.wakes++; l.mu.Unlock() }
func (l *fakeLease) Close(cause error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed, l.closeCause = true, cause
}
func (l *fakeLease) OnScreen() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.onScreen }
func (l *fakeLease) Idle() bool     { l.mu.Lock(); defer l.mu.Unlock(); return l.idle }
func (l *fakeLease) Held() bool     { l.mu.Lock(); defer l.mu.Unlock(); return l.held }
func (l *fakeLease) WakeConfirmed(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.taken[id]
}
func (l *fakeLease) set(f func(*fakeLease)) { l.mu.Lock(); defer l.mu.Unlock(); f(l) }

// helper runs ListenWake in the background and waits until it is ready.
type helper struct {
	lease  *fakeLease
	dir    string
	cancel context.CancelFunc
	done   chan error
	target model.Session
}

func startHelper(t *testing.T, body string, mutate func(*WakeOptions)) *helper {
	t.Helper()
	env, dir := fakeAgy(t, body)
	lease := newFakeLease()
	ready := make(chan struct{})
	opts := WakeOptions{
		Env: env, OwnerAlive: func() bool { return true }, Enabled: func() bool { return true },
		Ready: func() error { close(ready); return nil }, Interval: 20 * time.Millisecond,
	}
	if mutate != nil {
		mutate(&opts)
	}
	ctx, cancel := context.WithCancel(t.Context())
	h := &helper{lease: lease, dir: dir, cancel: cancel, done: make(chan error, 1)}
	go func() {
		h.done <- New(true).ListenWake(ctx, func() (WakeLease, error) { return lease, nil }, opts)
	}()
	t.Cleanup(func() { cancel(); <-h.done })
	select {
	case <-ready:
	case err := <-h.done:
		h.done <- err
		return h
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not become ready")
	}
	lease.mu.Lock()
	endpoint := *lease.armed
	lease.mu.Unlock()
	h.target = model.Session{Generation: lease.gen, Listener: &model.ListenerLease{ID: "l1", Generation: lease.gen, Endpoint: endpoint}}
	return h
}

func (h *helper) send(t *testing.T, id string) model.Receipt {
	t.Helper()
	return New(true).Deliver(t.Context(), model.Message{ID: id}, h.target)
}

// wakeCalls counts the wake calls: the start made one more call, the connection check.
func (h *helper) wakeCalls(t *testing.T) int {
	t.Helper()
	return callCount(t, h.dir) - 1
}

func (h *helper) result(t *testing.T) error {
	t.Helper()
	select {
	case err := <-h.done:
		h.done <- err
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not end")
	}
	return nil
}

func TestAHintWakesTheChatOnceAndIsEchoed(t *testing.T) {
	h := startHelper(t, "exit 0", nil)
	receipt := h.send(t, "m1")
	if receipt.Status != model.StatusWakeWritten || h.wakeCalls(t) != 1 || h.lease.wakes != 1 || !h.lease.confirmed {
		t.Fatalf("receipt %+v, %d calls, %d wakes, confirmed %v", receipt, h.wakeCalls(t), h.lease.wakes, h.lease.confirmed)
	}
}

func TestOnlyAValidUnreadHintOfTheRightGenerationWakes(t *testing.T) {
	h := startHelper(t, "exit 0", nil)
	h.lease.set(func(l *fakeLease) { l.read["read"] = true })
	if r := h.send(t, "unknown"); r.Status == model.StatusWakeWritten {
		t.Fatalf("a hint for another recipient's message was echoed: %+v", r)
	}
	if r := h.send(t, "read"); r.Status != model.StatusWakeWritten {
		t.Fatalf("a hint for a read message was not echoed: %+v", r)
	}
	h.target.Generation = "stale"
	if r := h.send(t, "m1"); r.Status == model.StatusWakeWritten {
		t.Fatalf("a hint of an old generation was echoed: %+v", r)
	}
	if h.wakeCalls(t) != 0 {
		t.Fatalf("%d calls for hints that must not wake", h.wakeCalls(t))
	}
}

func TestAChatThatIsNotOnScreenGetsNoCallAndTheHelperStaysArmed(t *testing.T) {
	h := startHelper(t, "exit 0", nil)
	h.lease.set(func(l *fakeLease) { l.onScreen = false })
	if r := h.send(t, "m1"); r.Status == model.StatusWakeWritten || h.wakeCalls(t) != 0 {
		t.Fatalf("receipt %+v, %d calls", r, h.wakeCalls(t))
	}
	h.lease.set(func(l *fakeLease) { l.onScreen = true })
	if r := h.send(t, "m2"); r.Status != model.StatusWakeWritten || h.wakeCalls(t) != 1 {
		t.Fatalf("the chat on screen again was not woken: %+v, %d calls", r, h.wakeCalls(t))
	}
}

func TestTheHelperEndsWithItsClientProcess(t *testing.T) {
	var alive sync.Map
	alive.Store("alive", true)
	h := startHelper(t, "exit 0", func(o *WakeOptions) {
		o.OwnerAlive = func() bool { _, ok := alive.Load("alive"); return ok }
	})
	alive.Delete("alive")
	var stop *StopError
	if err := h.result(t); !errors.As(err, &stop) || stop.Reason != ReasonOwnerGone {
		t.Fatalf("result %v", err)
	}
	if !h.lease.closed {
		t.Fatal("the lease was not released")
	}
}

func TestTheHelperEndsWhenIdleWakeIsTurnedOffOrTheLeaseIsLost(t *testing.T) {
	var off sync.Map
	h := startHelper(t, "exit 0", func(o *WakeOptions) {
		o.Enabled = func() bool { _, ok := off.Load("off"); return !ok }
	})
	off.Store("off", true)
	var stop *StopError
	if err := h.result(t); !errors.As(err, &stop) || stop.Reason != ReasonOff {
		t.Fatalf("result %v", err)
	}
	h = startHelper(t, "exit 0", nil)
	h.lease.set(func(l *fakeLease) { l.held = false })
	if err := h.result(t); !errors.As(err, &stop) || stop.Reason != ReasonLeaseLost {
		t.Fatalf("result %v", err)
	}
}

func TestTheHelperRefusesToStartWhereTheServerCannotBeReached(t *testing.T) {
	for _, test := range []struct{ body, reason string }{
		{"echo 'operation not permitted' >&2; exit 1", ReasonSandbox},
		{"echo 'ANTIGRAVITY_LS_ADDRESS is not set' >&2; exit 1", ReasonNoConnection},
		{"echo 'connection refused' >&2; exit 1", ReasonGone},
	} {
		env, _ := fakeAgy(t, test.body)
		lease := newFakeLease()
		err := New(true).ListenWake(t.Context(), func() (WakeLease, error) { return lease, nil }, WakeOptions{Env: env})
		var stop *StopError
		if !errors.As(err, &stop) || stop.Reason != test.reason || lease.armed != nil || !lease.closed {
			t.Fatalf("%q: err %v, armed %v, closed %v", test.reason, err, lease.armed, lease.closed)
		}
	}
}

func TestAnAnswerThatIsNotInTheTableDoesNotStopTheStart(t *testing.T) {
	h := startHelper(t, "echo 'a new message' >&2; exit 3", nil)
	if h.lease.armed == nil || !h.lease.confirmed {
		t.Fatal("an unknown answer to the connection check stopped the start")
	}
}

func TestACanceledContextEndsTheHelperCleanlyAndFreesTheLease(t *testing.T) {
	h := startHelper(t, "exit 0", nil)
	h.cancel()
	if err := h.result(t); err != nil || !h.lease.closed || h.lease.closeCause != nil {
		t.Fatalf("result %v, closed %v, cause %v", err, h.lease.closed, h.lease.closeCause)
	}
}

func TestAnAcquireErrorIsReturnedAsIs(t *testing.T) {
	want := syscall.EPERM
	err := New(true).ListenWake(t.Context(), func() (WakeLease, error) { return nil, want }, WakeOptions{})
	if !errors.Is(err, want) {
		t.Fatalf("err %v", err)
	}
}
