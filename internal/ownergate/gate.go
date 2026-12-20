// Package ownergate asks the owner to confirm a change that agents must not
// make alone. Commands ask through a Gate and never read the terminal
// themselves, so the way of asking can change without a change to a command.
package ownergate

import (
	"context"
	"errors"
)

// Request is what the owner is shown and asked.
type Request struct {
	// Screen shows what changes, one line each.
	Screen []string
	// Question is the last line, for example "Retire this chat? [y/N]".
	Question string
	// Reason is a short plain sentence for a way of asking that cannot show
	// the screen. The terminal does not use it.
	Reason string
}

// Gate asks the owner. It returns the way the owner answered, for the record
// of the change, or an error when the answer was not a clear yes.
type Gate interface {
	Confirm(ctx context.Context, r Request) (method string, err error)
}

var (
	// ErrDeclined means the owner said no, did not answer in time, or cancelled.
	ErrDeclined = errors.New("declined")
	// ErrNoTerminal means there is no terminal to ask at.
	ErrNoTerminal = errors.New("run this in your own terminal")
	// ErrAgentChat means the command runs inside an agent chat.
	ErrAgentChat = errors.New("this command runs inside an agent chat; ask the owner to run it in their own terminal")
)
