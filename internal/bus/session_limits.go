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
	// HideIdleAfter is how long a session of unknown liveness may show no
	// activity before the lists leave it out. The session stays reachable by ID
	// and name; the lists say how many they hide.
	HideIdleAfter time.Duration
}

// Defaults of SessionLimits.
const (
	DefaultBusyStaleAfter       = 30 * time.Minute
	DefaultInactiveWarningAfter = 4 * time.Hour
	DefaultHideIdleAfter        = 72 * time.Hour
)

var defaultSessionLimits = SessionLimits{BusyStaleAfter: DefaultBusyStaleAfter, InactiveWarningAfter: DefaultInactiveWarningAfter, HideIdleAfter: DefaultHideIdleAfter}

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

// AgeWords writes a time span in minutes and hours, and in days from two days
// on: "7 min", "5 h", "5 h 3 min", "3 days".
func AgeWords(age time.Duration) string {
	if age >= 48*time.Hour {
		return strconv.Itoa(int(age/(24*time.Hour))) + " days"
	}
	minutes := int(age / time.Minute)
	if minutes < 60 {
		return strconv.Itoa(minutes) + " min"
	}
	if minutes%60 == 0 {
		return strconv.Itoa(minutes/60) + " h"
	}
	return strconv.Itoa(minutes/60) + " h " + strconv.Itoa(minutes%60) + " min"
}

// idleFor tells whether a session of unknown liveness has shown no activity,
// of unknown liveness has shown no activity for longer than the limit. A session
// with a live or exited owner, a retired one, one that waits at a permission
// prompt, or one with no readable time never counts.
func idleFor(limit time.Duration, state model.SessionState, liveness model.Liveness, updatedAt string, now time.Time) bool {
	if limit <= 0 || state == model.StateApproval || state == model.StateRetired || (liveness != "" && liveness != model.LivenessUnknown) {
		return false
	}
	updated, err := time.Parse(time.RFC3339Nano, updatedAt)
	return err == nil && now.Sub(updated) > limit
}

// HideIdleRows leaves out the sessions of unknown liveness that have been idle
// longer than the limit, and says how many it left out. The caller's own row is
// never left out, and neither is a row that shows a failed last turn.
func (l SessionLimits) HideIdleRows(rows []AgentInfo, now time.Time) (shown []AgentInfo, hidden int) {
	shown = make([]AgentInfo, 0, len(rows))
	for _, row := range rows {
		if !row.Self && row.LastTurn == "" && idleFor(l.HideIdleAfter, row.State, row.Liveness, row.UpdatedAt, now) {
			hidden++
			continue
		}
		shown = append(shown, row)
	}
	return shown, hidden
}

// HideIdleSessions is HideIdleRows for session records.
func (l SessionLimits) HideIdleSessions(sessions []model.Session, now time.Time) (shown []model.Session, hidden int) {
	shown = make([]model.Session, 0, len(sessions))
	for _, session := range sessions {
		if !session.Retired && idleFor(l.HideIdleAfter, session.State, session.Liveness, session.UpdatedAt, now) {
			hidden++
			continue
		}
		shown = append(shown, session)
	}
	return shown, hidden
}
