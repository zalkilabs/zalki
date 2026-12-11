package bus

import (
	"errors"
	"os"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// DefaultUnconfirmedAfter is how long a message may be an attempt with no outcome before Zalki gives
// it the outcome "unknown": see settleUnconfirmed.
const DefaultUnconfirmedAfter = 30 * time.Minute

// WithUnconfirmedAfter sets that time. Zero turns the rule off. It changes only a label: the message
// is never delivered, replayed or resent, and no check of who may send or receive depends on it.
func WithUnconfirmedAfter(d time.Duration) StoreOption {
	return func(s *Store) { s.unconfirmedAfter = d }
}

// A message is an attempt from the moment a send starts until the transport records a receipt. When
// the process that tried it ended before it wrote one (and the chat then closed, started again, or was
// deleted), nothing will ever write one, and the sender would read "queued" for ever. A prune settles
// such a message as unknown (unknown_after_timeout) when all of this is true under the journal lock,
// on the record read again:
//   - it is an open attempt: no receipt, no acknowledgement, not held;
//   - the grace passed since the latest time it became an attempt (a permission prompt that
//     released it starts a new attempt);
//   - its recipient is gone for sure: the record is absent, retired, or has another generation.
//
// A record that cannot be read is no proof of anything, so the message is left alone. A late
// acknowledgement still shows as read, and a message that is not an open attempt is never touched.

// settleUnconfirmed gives one open attempt its final outcome when the rules above hold.
func settleUnconfirmed(s Store, listed model.Message, now time.Time) (int, error) {
	if s.unconfirmedAfter <= 0 || !listed.UnconfirmedFor(s.unconfirmedAfter, now) {
		return 0, nil
	}
	msg, err := s.message(listed.ID)
	if permanentPruneMessageError(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !msg.UnconfirmedFor(s.unconfirmedAfter, now) {
		return 0, nil
	}
	gone, err := recipientIsGone(s, msg)
	if err != nil || !gone {
		return 0, err
	}
	if err := msg.SettleUnconfirmed(); err != nil {
		return 0, err
	}
	return 1, s.saveMessage(fitRecord(msg))
}

// recipientIsGone says that nothing can receive msg any more: its chat has no record, or the
// record is retired or has another generation. A format error proves nothing.
// A transient read error must stop expiry in prune.
func recipientIsGone(s Store, msg model.Message) (bool, error) {
	if !isChatAddress(msg.To) {
		return false, nil
	}
	record, raw, err := readSessionEvidence(s, msg.To)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true, nil
	case err != nil && raw != nil, errors.Is(err, statefile.ErrInvalidFile), model.ErrorCodeOf(err) == model.CodeInvalidInput:
		return false, nil
	case err != nil:
		return false, err
	}
	return record.Retired || (model.IsCanonicalUUID(msg.TargetGeneration) && record.Generation != msg.TargetGeneration), nil
}

// countUnconfirmed counts, without changing anything, the open attempts that a prune would settle now.
// Like the prune it reads every message file. The caller holds the journal lock.
func countUnconfirmed(s Store, now time.Time) (int, error) {
	if s.unconfirmedAfter <= 0 {
		return 0, nil
	}
	count := 0
	err := s.eachMessage(func(_ string, msg model.Message, readErr error) error {
		if readErr == nil && msg.UnconfirmedFor(s.unconfirmedAfter, now) {
			if gone, _ := recipientIsGone(s, msg); gone {
				count++
			}
		}
		return nil
	})
	return count, err
}
