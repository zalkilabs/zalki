package bus

import (
	"strconv"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// SessionLimits are the times after which Zalki says a session shows no
// activity. They only change what people read; they never change a stored state
// or where a message goes. Zero turns a limit off.
type SessionLimits struct {
	// BusyStaleAfter is how long a busy session may be without any hook before it
	// is shown as "busy, may be idle". A long tool call sends no hook, so this
	// is a hint and not proof.
	BusyStaleAfter time.Duration
	// InactiveWarningAfter is how long a session may show no activity before a
	// send to it carries a warning.
	InactiveWarningAfter time.Duration
}

// Defaults of SessionLimits.
const (
	DefaultBusyStaleAfter       = 30 * time.Minute
	DefaultInactiveWarningAfter = 4 * time.Hour
)

var defaultSessionLimits = SessionLimits{BusyStaleAfter: DefaultBusyStaleAfter, InactiveWarningAfter: DefaultInactiveWarningAfter}

// WithSessionLimits sets the limits of a Store.
func WithSessionLimits(limits SessionLimits) StoreOption {
	return func(s *Store) { s.sessionLimits = limits }
}

// SessionLimits returns the limits of the store.
func (s Store) SessionLimits() SessionLimits { return s.sessionLimits }

// SessionLimits returns the limits of the service's store.
func (s *Service) SessionLimits() SessionLimits { return s.Store.SessionLimits() }

// BusyStaleFor tells how long a session has been busy without activity, when
// that is longer than the limit. updatedAt is the time of its last activity.
func (l SessionLimits) BusyStaleFor(state model.SessionState, updatedAt string, now time.Time) (time.Duration, bool) {
	if state != model.StateBusy || l.BusyStaleAfter <= 0 {
		return 0, false
	}
	updated, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil || now.Sub(updated) < l.BusyStaleAfter {
		return 0, false
	}
	return now.Sub(updated), true
}

// AgeWords writes a time span in minutes and hours: "7 min", "5 h", "5 h 3 min".
func AgeWords(age time.Duration) string {
	minutes := int(age / time.Minute)
	if minutes < 60 {
		return strconv.Itoa(minutes) + " min"
	}
	if minutes%60 == 0 {
		return strconv.Itoa(minutes/60) + " h"
	}
	return strconv.Itoa(minutes/60) + " h " + strconv.Itoa(minutes%60) + " min"
}
