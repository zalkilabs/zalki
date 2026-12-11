package bus

import (
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/model"
)

func admissionEpochFloor(meta eventMetadata) admissionCoverage {
	return admissionCoverage{Schema: admissionSchema, Through: admissionCursor{Epoch: meta.Epoch}}
}

// A missing/invalid checkpoint is unknown, never evidence to keep an exemption.
// Holds precede the new floor. A failed replace can expose either safe floor.
func resetAdmissionCoverage(files admissionFiles, meta eventMetadata, head admissionCursor) (admissionCoverage, error) {
	records, err := files.records()
	if err != nil {
		return admissionCoverage{}, err
	}
	token := newID()
	for _, r := range records {
		if r.Available {
			if err := applyAdmissionHoldLocked(files, r.Subject, r.Owner, token, admissionBuild()); err != nil {
				return admissionCoverage{}, err
			}
		}
	}
	floor := admissionEpochFloor(meta)
	if head != (admissionCursor{}) {
		floor.Through = head
	}
	if err := files.writeNamed("coverage.json", floor); err != nil {
		return admissionCoverage{}, err
	}
	return floor, nil
}

func admissionCoverageAtHead(v admissionSnapshot) (admissionCoverage, error) {
	floor, err := v.files.readCoverage()
	if err != nil || floor.Through.Epoch != v.meta.Epoch || floor.Through.Sequence > v.meta.Last || v.meta.Count > 0 && !floor.coversRemovedPrefix(v.meta) {
		return resetAdmissionCoverage(v.files, v.meta, v.head)
	}
	return floor, nil
}

// Candidate preparations/publication receipts are positive proof that their
// exact peer protection already ran. Current owner alone is not historical scope.
func admissionKnownRegistration(files admissionFiles, record eventRecord, records []admissionRecord) bool {
	for _, r := range records {
		if r.Subject.Actor != record.Event.Session.ID || r.Subject.Generation != record.Event.Session.Generation {
			continue
		}
		at := admissionCursor{record.Epoch, record.Sequence, record.Event.ID}
		if r.Publication != nil && r.Publication.At == at {
			return true
		}
		if r.Operation != nil && r.Operation.Kind == "arrival" && admissionOperationActive(r.Operation) && admissionPeersProtected(files, r.Operation) == nil {
			current, err := readAdmissionCore(files.root, r.Subject)
			if err == nil && admissionProposal(current) == r.Operation.Proposal && sameAdmissionOwner(current.Owner, r.Operation.NextOwner) {
				return true
			}
		}
	}
	return false
}

func applyAdmissionRegistrationEvent(files admissionFiles, event eventRecord) error {
	if !isAdmissionRegistration(event) {
		return nil
	}
	records, err := files.records()
	if err != nil {
		return err
	}
	if admissionKnownRegistration(files, event, records) {
		return nil
	}
	at := admissionCursor{event.Epoch, event.Sequence, event.Event.ID}
	for _, r := range records {
		if r.Checkpoint.covers(at) || admissionHasReceipt(r, event.Event.ID) {
			continue
		}
		if err := applyAdmissionHoldLocked(files, r.Subject, r.Owner, event.Event.ID, admissionBuild()); err != nil {
			return err
		}
	}
	return nil
}

func reconcileAdmissionEvents(v admissionSnapshot, floor admissionCoverage) error {
	for n := floor.Through.Sequence + 1; n <= v.meta.Last; n++ {
		record, err := admissionEventAt(v.files.root, v.meta, n)
		if err != nil {
			return err
		}
		if err := applyAdmissionRegistrationEvent(v.files, record); err != nil {
			return err
		}
	}
	return nil
}

// Existing retention calls this before committing an event/evicting its prefix.
// Ordinary non-Grok work never fails because the optional admission floor fails.
// No callback takes another lock. A stale floor yields conservative Grok recovery.
func retainAdmissionCoverage(dir string, meta eventMetadata) {
	retainAdmissionCoverageFiles(admissionFilesFor(Store{dir: dir}), meta)
}

func retainAdmissionCoverageFiles(files admissionFiles, meta eventMetadata) {
	if _, err := os.Lstat(filepath.Join(files.root, "admission", "grok-v1")); err != nil {
		return
	}
	floor, err := files.readCoverage()
	if err != nil || floor.Through.Epoch != meta.Epoch || floor.Through.Sequence > meta.Last || !floor.coversRemovedPrefix(meta) {
		return
	}
	if floor.Through.Sequence >= meta.First {
		return
	} // This eviction is already covered.
	pending, err := files.pending()
	if err != nil || len(pending) != 0 {
		return
	} // Never change a pending preimage here.
	records, err := files.records()
	if err != nil || len(records) == 0 {
		return
	}
	for _, r := range records {
		if admissionOperationActive(r.Operation) {
			return
		}
	}
	events := make([]eventRecord, 0, meta.Last-floor.Through.Sequence)
	for n := floor.Through.Sequence + 1; n <= meta.Last; n++ {
		event, err := admissionEventAt(files.root, meta, n)
		if err != nil {
			return
		}
		events = append(events, event)
	}
	// Peer effects are durable before the one batched floor write. A failed or
	// skipped checkpoint does not fail the core commit; later Grok recovery holds.
	_ = advanceAdmissionCoverageLocked(files, floor, events, func(r eventRecord) error { return applyAdmissionRegistrationEvent(files, r) })

}

func readAdmissionCore(dir string, subject admissionSubject) (model.Session, error) {
	var current model.Session
	path, err := (Store{dir: dir}).sessionRecordPath(subject.Actor)
	if err != nil {
		return current, err
	}
	if err := readRecord(path, &current, &current.Schema); err != nil {
		return current, err
	}
	if admissionSubjectOf(current) != subject || current.Retired {
		return current, admissionFailure("evidence_unavailable", nil)
	}
	return current, nil
}
