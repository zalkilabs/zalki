package agent

import (
	"context"
	"time"
)

// WakeEnv is what a wake helper needs to talk to the client of its own chat. The
// values come from the chat's tool shell. They are used for one call at a time
// and are never logged, stored or printed.
type WakeEnv struct {
	// Exe is the client command that serves the call.
	Exe string
	// ConversationID names the chat to wake.
	ConversationID string
	// Address and CSRF are the client's local server address and token.
	Address, CSRF string
}

// WakeLease is a core listener lease and the questions that the wake policy asks
// of it. The helper uses it from one goroutine, except its watch, which only
// calls Held.
type WakeLease interface {
	ListenerHandle
	// OnScreen says whether the lease's chat is on screen in its client process.
	OnScreen() bool
	// Idle says whether the chat is ready to start a turn.
	Idle() bool
	// WakeConfirmed says whether a woken turn took the message.
	WakeConfirmed(messageID string) bool
	// Held says whether the session still records this lease.
	Held() bool
}

// WakeOptions are the helper's surroundings. The functions are called from its
// watch every Interval.
type WakeOptions struct {
	// Env is the client's server of the chat.
	Env WakeEnv
	// OwnerAlive says whether the client process of the chat still runs.
	OwnerAlive func() bool
	// Enabled says whether idle wake is still on.
	Enabled func() bool
	// Ready is called once, when the helper listens and waits for hints.
	Ready func() error
	// Interval is how often the watch looks; zero means two seconds.
	Interval time.Duration
	// PerHour is the most turns this helper starts in one hour; zero means the adapter's default.
	PerHour int
}

// StopError says why a wake helper ended on its own. The reason is a fixed text
// of the adapter, never raw client output.
type StopError struct{ Reason string }

func (e *StopError) Error() string { return "wake helper stopped: " + e.Reason }

// WakeListener is an optional adapter capability: a helper that wakes an idle
// chat through its client's own interface. The caller supplies lease acquisition;
// the adapter owns the socket and never changes the lease lifecycle. An end by
// itself returns a *StopError; the end by ctx returns nil.
type WakeListener interface {
	ListenWake(ctx context.Context, acquire func() (WakeLease, error), opts WakeOptions) error
}

// ListenerOffer is the answer to a hook that asks whether its chat should be
// asked to start the wake helper now. When Offered is true, core has left the
// one-use offer for the chat, and the hook builds the command from the paths of
// this Zalki installation.
type ListenerOffer struct {
	Offered              bool
	ConfigFile, StateDir string
}

// ListenerOfferHost is the hook host of a client that can offer its chat a wake
// helper. A hook asks at most once per interval for each chat: core says no while
// a helper runs, while an offer is still open, for a client that takes no
// helper, and when the hook does not run under the chat's own client process.
type ListenerOfferHost interface {
	OfferListener() ListenerOffer
}
