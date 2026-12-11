package agent

import "github.com/zalkilabs/zalki/internal/model"

// SessionOwnerAdapter supplies the process currently named for an exact native
// chat in the supplied client context. It is observation, not authentication or replacement
// evidence. A missing chat has no owner; an incomplete listing returns an error.
type SessionOwnerAdapter interface {
	SessionOwner(profile, nativeID string) (*model.ProcessRef, error)
}

// SessionOwnerObservationError marks parsed contradictory native evidence.
// Ordinary read errors do not establish a new ownership observation.
type SessionOwnerObservationError interface {
	error
	ObservedOwnerConflict() bool
}
