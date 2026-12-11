package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

// ActivityAttempt lets the authenticated external entry skip admission activity
// for an existing message identity. Reply names the parent; Body derives its ID.
// This is transient call data, never journal state or an identity credential.
type ActivityAttempt struct {
	MessageID string
	Body      string
	Reply     bool
}

// Caller has authenticated under this same lock. Existing/foreign/conflicting
// IDs all skip activity; the ordinary operation retains its existing checks and
// outcomes. No message or receipt leaves this private observation routine.
func admissionAttemptAlreadyPresent(s Store, current model.Session, key string, attempts []ActivityAttempt) (bool, error) {
	if len(attempts) == 0 {
		return false, nil
	}
	if len(attempts) != 1 {
		return false, model.NewError(model.CodeInvalidInput, "one activity attempt is required")
	}
	attempt := attempts[0]
	if err := model.ValidateMessageBody(attempt.Body, key); err != nil {
		return false, err
	}
	id := attempt.MessageID
	if attempt.Reply {
		parent, err := replies(s).replyParent(current.ID, id)
		if err != nil {
			return false, err
		}
		id = replyID(current.ID, parent.ID, attempt.Body)
	} else if id == "" {
		return false, nil
	}
	canonical, err := model.UUID(id)
	if err != nil {
		return false, err
	}
	if !attempt.Reply && reservedMessageID(canonical) {
		return false, model.NewError(model.CodeInvalidInput, "message_id uses a reserved version (8)")
	}
	_, err = s.message(canonical)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err // A failed lookup is not proof of absence.
}
