package antigravity

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Probe is what the wake policy asks about its chat. The helper answers from the
// Zalki state of its own lease.
type Probe interface {
	// Active says whether the chat is on screen in its client process.
	Active() bool
	// Idle says whether the chat is free to start a turn: not busy and not
	// waiting for a permission answer.
	Idle() bool
	// Confirmed says whether a woken turn has taken the message.
	Confirmed(messageID string) bool
}

// The limits of the wake policy.
const (
	mergeWindow    = 5 * time.Second
	wakesPerHour   = 20
	retryAfterGone = 2 * time.Second
	// missesToDisarm is how many wakes in a row may stay unconfirmed. After that
	// the helper stops: it would only add noise to a chat that does not answer.
	missesToDisarm = 2
)

// Why a hint did not start a turn. The sender sees "wake not confirmed" and the
// message waits for the chat's next hook; none of these texts reaches the chat.
var (
	errNotOnScreen = errors.New("the chat is not on screen in its Antigravity window")
	errBusy        = errors.New("the chat is busy or waits for a permission answer")
	errCapped      = errors.New("too many wakes for this chat in the last hour")
	errNotWoken    = errors.New("the wake was not accepted")
)

// Waker decides whether a validated hint wakes the chat, and wakes it. It is
// used from one goroutine: the hint loop.
type Waker struct {
	env   WakeEnv
	probe Probe
	// PerHour is the most turns started in one hour.
	PerHour int
	// Stop ends the helper for a fixed reason.
	Stop func(reason string)
	// Now and Sleep are replaced by tests.
	Now   func() time.Time
	Sleep func(time.Duration)

	mu       sync.Mutex
	last     time.Time
	hour     []time.Time
	awaiting string
	misses   int
}

// NewWaker returns the wake policy for one chat.
func NewWaker(env WakeEnv, probe Probe, stop func(reason string)) *Waker {
	return &Waker{env: env, probe: probe, Stop: stop, Now: time.Now, Sleep: time.Sleep, PerHour: wakesPerHour}
}

// Wake handles one validated, unread message. It returns nil when a turn was
// started or merged into one that was just started.
func (w *Waker) Wake(ctx context.Context, messageID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.probe.Active() {
		return errNotOnScreen
	}
	if !w.probe.Idle() {
		return errBusy
	}
	if w.disarmed() {
		return errNotWoken
	}
	now := w.Now()
	if !w.last.IsZero() && now.Sub(w.last) < mergeWindow {
		return nil
	}
	w.hour = keepSince(w.hour, now.Add(-time.Hour))
	if len(w.hour) >= w.PerHour {
		return errCapped
	}
	result := sendWake(ctx, w.env)
	if result.kind == callGone {
		w.Sleep(retryAfterGone)
		result = sendWake(ctx, w.env)
	}
	switch result.kind {
	case callStop, callGone:
		w.Stop(result.reason)
		return errNotWoken
	case callUnknown:
		w.awaiting = messageID
		return errNotWoken
	case callAccepted:
		// The wake was sent: the bookkeeping below counts it.
	}
	w.last = now
	w.hour = append(w.hour, now)
	w.awaiting = messageID
	return nil
}

// disarmed settles the previous wake and says whether too many in a row went
// unanswered. The previous wake counts as answered when its message was taken.
func (w *Waker) disarmed() bool {
	if w.awaiting != "" {
		if w.probe.Confirmed(w.awaiting) {
			w.misses = 0
		} else {
			w.misses++
		}
		w.awaiting = ""
	}
	if w.misses >= missesToDisarm {
		w.Stop(ReasonUnknown)
		return true
	}
	return false
}

func keepSince(times []time.Time, cutoff time.Time) []time.Time {
	kept := times[:0]
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}
