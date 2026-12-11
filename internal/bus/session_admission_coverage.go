package bus

import (
	"errors"
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

type admissionCoverage struct {
	Schema  int             `json:"schema"`
	Through admissionCursor `json:"through"`
}

func (c admissionCoverage) validate() error {
	if c.Schema != admissionSchema || !model.IsCanonicalUUID(c.Through.Epoch) {
		return statefile.ErrInvalidData
	}
	if c.Through.Sequence == 0 {
		if c.Through.EventID != "" {
			return statefile.ErrInvalidData
		}
		return nil
	}
	if !c.Through.valid() {
		return statefile.ErrInvalidData
	}
	return nil
}
func (f admissionFiles) readCoverage() (admissionCoverage, error) {
	b, err := f.readNamed("coverage.json")
	if err != nil {
		return admissionCoverage{}, err
	}
	var c admissionCoverage
	if err := statefile.DecodeStrictRecordJSON(b, &c); err != nil {
		return admissionCoverage{}, err
	}
	if err := c.validate(); err != nil {
		return admissionCoverage{}, err
	}
	return c, nil
}

// A sync failure may leave either exact floor visible. Required peer effects
// have already been synced, so either floor is safe, but the write error remains
// available to callers. No arbitrary third image is considered verified.
type admissionCoverageWrite struct {
	visible  admissionCoverage
	verified bool
	err      error
}

func writeAdmissionCoverageLocked(files admissionFiles, prior, next admissionCoverage) admissionCoverageWrite {
	if err := next.validate(); err != nil {
		return admissionCoverageWrite{err: err}
	}
	if err := files.writeNamed("coverage.json", next); err != nil {
		visible, readErr := files.readCoverage()
		if readErr == nil && (visible == prior || visible == next) {
			return admissionCoverageWrite{visible, true, err}
		}
		return admissionCoverageWrite{err: errors.Join(err, readErr)}
	}
	return admissionCoverageWrite{next, true, nil}
}

// Called by retention before eviction. Effects are idempotent durable peer
// holds, never grants. Non-Grok events advance the floor without touching chats.
func advanceAdmissionCoverageLocked(files admissionFiles, prior admissionCoverage, events []eventRecord, apply func(eventRecord) error) admissionCoverageWrite {
	if err := prior.validate(); err != nil {
		return admissionCoverageWrite{err: err}
	}
	next := prior
	for _, record := range events {
		if err := record.validate(); err != nil {
			return admissionCoverageWrite{err: err}
		}
		if record.Epoch != next.Through.Epoch || record.Sequence != next.Through.Sequence+1 {
			return admissionCoverageWrite{err: statefile.ErrInvalidData}
		}
		if isAdmissionRegistration(record) {
			if apply == nil {
				return admissionCoverageWrite{err: statefile.ErrInvalidData}
			}
			if err := apply(record); err != nil {
				return admissionCoverageWrite{err: err}
			}
		}
		next.Through = admissionCursor{record.Epoch, record.Sequence, record.Event.ID}
	}
	if next == prior {
		return admissionCoverageWrite{prior, true, nil}
	}
	return writeAdmissionCoverageLocked(files, prior, next)
}
func isAdmissionRegistration(record eventRecord) bool {
	return record.Event.Type == model.EventSessionRegistered && strings.HasPrefix(record.Event.Session.ID, "grok:")
}

// A floor exactly First-1 covers the removed prefix. The current owner/group
// of an old registration is NOT historical membership evidence; the effect
// callback must conservatively handle that uncertainty before advancing.
func (c admissionCoverage) coversRemovedPrefix(meta eventMetadata) bool {
	return c.validate() == nil && meta.validate(maxRetainedEvents) == nil && c.Through.Epoch == meta.Epoch && c.Through.Sequence >= meta.First-1 && c.Through.Sequence <= meta.Last
}

func admissionUncoveredRange(checkpoint admissionCursor, floor admissionCoverage, meta eventMetadata) (uint64, uint64, error) {
	if !checkpoint.valid() || checkpoint == (admissionCursor{}) || meta.validate(maxRetainedEvents) != nil || checkpoint.Epoch != meta.Epoch || checkpoint.Sequence > meta.Last {
		return 0, 0, admissionFailure("evidence_unavailable", nil)
	}
	through := checkpoint.Sequence
	if floor.coversRemovedPrefix(meta) && floor.Through.Sequence > through {
		through = floor.Through.Sequence
	}
	if through < meta.First-1 {
		return 0, 0, admissionFailure("evidence_unavailable", nil)
	}
	if through == meta.Last {
		return 0, 0, nil
	}
	return through + 1, meta.Last, nil
}
