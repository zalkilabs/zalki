package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// The helper's types are part of the agent contract; the names are kept here.
type (
	WakeLease   = agent.WakeLease
	WakeOptions = agent.WakeOptions
	StopError   = agent.StopError
)

var _ agent.WakeListener = Adapter{}

// Stop reasons that are not a failed call. They are the fixed texts of the
// helper's last line.
const (
	ReasonOwnerGone = "Antigravity has quit"
	ReasonOff       = "idle wake is off"
	ReasonLeaseLost = "the helper was replaced"
)

// ListenWake runs the helper: it takes the lease, checks that the language
// server can be reached from here, listens for hints on a private socket, and
// wakes the chat for each valid hint under the wake policy. It ends when the
// client process quits, when the lease is lost, when idle wake is turned off,
// when the policy stops it, or when ctx ends. An end by itself returns a
// *StopError; the end by ctx returns nil.
func (Adapter) ListenWake(ctx context.Context, acquire func() (WakeLease, error), opts WakeOptions) (resultErr error) {
	lease, err := acquire()
	if err != nil {
		return err
	}
	defer func() { lease.Close(resultErr) }()
	if result := checkConnection(ctx, opts.Env); result.kind == callStop || result.kind == callGone {
		return &StopError{Reason: result.reason}
	}
	listener, cleanup, err := wakelisten.Open("zalki-agy-")
	if err != nil {
		return err
	}
	defer cleanup()
	defer listener.Close() //nolint:errcheck // Cancellation may already have closed the listener.
	endpoint, err := agent.InspectEndpoint(listener.Addr().String())
	if err != nil {
		return err
	}
	if err := lease.Arm(endpoint); err != nil {
		return err
	}
	if err := lease.Confirm(confirmWithoutState); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reason := newReason()
	waker := NewWaker(opts.Env, leaseProbe{lease}, func(why string) { reason.set(why); cancel() })
	waker.PerHour = cmp.Or(opts.PerHour, waker.PerHour)
	go watch(ctx, lease, opts, func(why string) { reason.set(why); cancel() })
	if opts.Ready != nil {
		if err := opts.Ready(); err != nil {
			return err
		}
	}
	serveErr := wakelisten.Serve(ctx, listener, lease, "Antigravity helper",
		func(id string) error { return waker.Wake(ctx, id) },
		func(error) bool { return false }, lease.RejectHint)
	if why := reason.get(); why != "" {
		return &StopError{Reason: why}
	}
	return serveErr
}

// confirmWithoutState completes the setup and leaves the adapter state as it is.
func confirmWithoutState(model.SessionView) (json.RawMessage, error) { return nil, nil }

// leaseProbe answers the wake policy from a lease.
type leaseProbe struct{ lease WakeLease }

func (p leaseProbe) Active() bool                    { return p.lease.OnScreen() }
func (p leaseProbe) Idle() bool                      { return p.lease.Idle() }
func (p leaseProbe) Confirmed(messageID string) bool { return p.lease.WakeConfirmed(messageID) }

// watch ends the helper when its client process has gone, when its lease is no
// longer the session's, or when idle wake was turned off.
func watch(ctx context.Context, lease WakeLease, opts WakeOptions, stop func(string)) {
	interval := opts.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		switch {
		case opts.OwnerAlive != nil && !opts.OwnerAlive():
			stop(ReasonOwnerGone)
			return
		case opts.Enabled != nil && !opts.Enabled():
			stop(ReasonOff)
			return
		case !lease.Held():
			stop(ReasonLeaseLost)
			return
		}
	}
}

// stopReason keeps the first reason that ends the helper.
type stopReason struct {
	mu  sync.Mutex
	why string
}

func newReason() *stopReason { return &stopReason{} }

func (r *stopReason) set(why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.why == "" {
		r.why = why
	}
}

func (r *stopReason) get() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.why
}
