package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

type admissionRegistration struct {
	record    *admissionRecord
	previous  model.Session
	preserved bool
}

// Called before the listener-cycle ownerless fence or any core publication.
// The existing journal lock covers the full owner/generation/listener decision.
func prepareRegistrationAdmission(s Store, next *model.Session, previous model.Session, preserved bool, issuing ...admissionFreshGuard) (admissionRegistration, error) {
	plan := admissionRegistration{previous: previous, preserved: preserved}
	if next.Kind != "grok" {
		return plan, nil
	}
	fresh := admissionFreshGuard{}
	if len(issuing) == 1 {
		fresh = issuing[0]
	}
	entry := admissionNewArrivalOwner
	observed := *next
	if preserved {
		entry, observed.Owner = admissionExistingArrivalOwner, previous.Owner
	}
	owner, _, nativeErr := observeGuardedAdmissionOwner(s, observed, entry, &fresh)
	if nativeErr != nil || owner == nil && !preserved {
		return plan, admissionFailure("registration_native_owner", nativeErr)
	}
	v, err := reconcileAdmissionLocked(s, fresh)
	if err != nil {
		if !preserved {
			guardErr := guardAdmissionNativeObservation(s, *next, owner, true, &admissionFreshGuard{})
			err = errors.Join(err, guardErr)
		}
		return plan, admissionFailure("registration_reconciliation", err)
	}
	next.Owner = owner
	peers, all := registrationAdmissionPeers(v, *next, previous, preserved)
	var r admissionRecord
	if preserved {
		r, err = preparePreservedAdmission(v, previous, *next, peers, all)
	} else {
		r, err = prepareAdmissionArrivalLocked(v.files, *next, peers, all, v.head, admissionBuild())
	}
	if err != nil {
		return plan, admissionFailure("registration_preparation", err)
	}
	if r.Operation == nil || !admissionOperationActive(r.Operation) {
		return plan, nil
	}
	r, err = captureWideAdmissionGuard(v, r)
	if err != nil {
		return plan, admissionFailure("registration_scope", err)
	}
	plan.record = &r
	if err := protectAdmissionPeersLocked(v.files, r.Subject, admissionBuild()); err != nil {
		return plan, admissionFailure("evidence_unavailable", err)
	}
	return plan, nil
}

func preparePreservedAdmission(v admissionSnapshot, previous, next model.Session, peers []admissionSubject, all bool) (admissionRecord, error) {
	r, err := v.files.read(admissionSubjectOf(previous))
	if err != nil {
		return r, err
	}
	if equalAdmissionOwner(previous.Owner, next.Owner) {
		return r, nil // Duplicate registration never clears an existing hold.
	}
	w := captureAdmissionActivity(previous, r.Barrier)
	r, err = prepareAdmissionOwnerLocked(v.files, w, previous, next, peers, v.head)
	if err == nil && all && r.Operation != nil {
		r.Operation.ScopeAll = true
		err = v.files.write(r)
	}
	return r, err
}

func registrationAdmissionPeers(v admissionSnapshot, next, previous model.Session, preserved bool) ([]admissionSubject, bool) {
	all := next.Owner == nil || preserved && previous.Owner == nil
	var peers []admissionSubject
	for _, r := range v.records {
		if r.Subject == admissionSubjectOf(next) {
			continue
		}
		if all || registrationAdmissionPeer(r, next, previous) {
			peers = append(peers, r.Subject)
		}
	}
	return peers, all
}

func completeRegistrationAdmission(s Store, next model.Session, plan admissionRegistration) error {
	if plan.record == nil {
		return nil
	}
	files := admissionFilesFor(s)
	if plan.preserved {
		if next.Owner == nil {
			r, err := files.read(plan.record.Subject)
			if err != nil {
				return err
			}
			r.Owner = nil
			return finishUnverifiableAdmission(files, r)
		}
		return completeAdmissionOwnerLocked(files, next)
	}
	return completeRegistrationArrival(s, next, plan)
}

func completeRegistrationArrival(s Store, next model.Session, plan admissionRegistration) error {
	files := admissionFilesFor(s)
	fresh := admissionFreshGuard{}
	owner, conflict, nativeErr := observeGuardedAdmissionOwner(s, next, admissionCompletionOwner, &fresh)
	if nativeErr != nil {
		return admissionFailure("completion_native_owner", nativeErr)
	}

	if err := retirePreviousAdmissionGeneration(files, next, plan.previous); err != nil {
		return err
	}
	v, err := admissionCompletionSnapshot(s, plan.record.Subject)
	if err != nil {
		return err
	}
	currentRecord, err := files.read(plan.record.Subject)
	if err != nil {
		return err
	}
	floor, err := admissionCoverageAtHead(v)
	if err != nil {
		return err
	}
	if err := reconcileAdmissionTopology(v); err != nil {
		return err
	}
	if err := reconcileAdmissionEvents(v, floor); err != nil {
		return err
	}
	at, found, err := admissionPublicationEvent(v, currentRecord)
	if err != nil {
		return err
	}
	if !found {
		return finishUnverifiableAdmission(files, currentRecord)
	}
	verified := !conflict && sameAdmissionOwner(owner, next.Owner)
	return completeAdmissionArrivalLocked(files, next, admissionPublicationProof{currentRecord.Subject, currentRecord.Operation.Proposal, at, v.head, verified})
}

func retirePreviousAdmissionGeneration(files admissionFiles, next, previous model.Session) error {
	if previous.ID != "" && admissionSubjectOf(previous) != admissionSubjectOf(next) {
		old, err := files.read(admissionSubjectOf(previous))
		if err == nil {
			old.Missing, old.Available, old.Origin, old.Credential = true, false, "", "" // One valid held/missing image.
			if err := files.write(old); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func admissionCompletionSnapshot(s Store, subject admissionSubject) (admissionSnapshot, error) {
	v, err := readAdmissionSnapshot(s)
	if err != nil {
		return v, err
	}
	if err := recoverAdmissionOrphansLocked(v.files, v.rows, true, admissionBuild()); err != nil {
		return v, err
	}
	if err := initializeAdmissionRows(v); err != nil {
		return v, err
	}
	v.records, err = v.files.records()
	if err != nil {
		return v, err
	}
	active, err := v.files.read(subject)
	if err != nil {
		return v, err
	}
	active, err = captureWideAdmissionGuard(v, active)
	if err != nil {
		return v, err
	}
	return v, protectAdmissionPeersLocked(v.files, active.Subject, admissionBuild())
}

// Owner refresh uses the same existing lock/publication sink as before. Grok
// protects admission before the ownerless cycle fence and final write.
func withRememberedAdmission(s Store, previous model.Session, next *model.Session, publish func() error, issuing ...admissionFreshGuard) error {
	if next.Kind != "grok" || next.Retired || equalAdmissionOwner(previous.Owner, next.Owner) {
		return publish()
	}
	plan, err := prepareRegistrationAdmission(s, next, previous, true, issuing...)
	if err != nil {
		return err
	}
	next.Listener = retainedRegistrationListener(s, previous, next.Owner)
	if err := prepareCredentialListenerCycle(s, previous, *next); err != nil {
		return err
	}
	if err := publish(); err != nil {
		return err
	}
	return completeRegistrationAdmission(s, *next, plan)
}

func registrationAdmissionPeer(r admissionRecord, next, previous model.Session) bool {
	inNext := r.Subject.Profile == admissionSubjectOf(next).Profile && sameAdmissionOwner(r.Owner, next.Owner)
	inPrior := previous.ID != "" && !previous.Retired && r.Subject.Profile == admissionSubjectOf(previous).Profile && sameAdmissionOwner(r.Owner, previous.Owner)
	ungrouped := r.Owner == nil || processLiveness(r.Owner) != model.LivenessAlive
	captured := r.Operation != nil && admissionOperationActive(r.Operation) && (sameAdmissionOwner(r.Operation.PriorOwner, next.Owner) || sameAdmissionOwner(r.Operation.NextOwner, next.Owner))
	return inNext || inPrior || ungrouped || captured
}
