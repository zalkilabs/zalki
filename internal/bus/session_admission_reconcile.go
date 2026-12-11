package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

// Only Grok admission/registration/activity calls this. Core WAL/reply recovery
// has already run under the same lock. Accepted-ID replay stays outside it.
func reconcileAdmissionLocked(s Store, issuing ...admissionFreshGuard) (admissionSnapshot, error) {
	v, err := readAdmissionSnapshot(s)
	if err != nil {
		return v, err
	}
	stable, err := admissionSnapshotUnchanged(v)
	if err != nil {
		return v, err
	}
	if stable {
		return v, nil
	}
	// Orphan T may still name an available terminal U as its exact preimage.
	// No initialization/reset/retention writer may replace U before recovery.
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
	if err := recoverAdmissionPreparations(s, v, issuing...); err != nil {
		return v, err
	}
	v.records, err = v.files.records()
	if err != nil {
		return v, err
	}
	floor, err := admissionCoverageAtHead(v)
	if err != nil {
		return v, err
	}
	if err := reconcileAdmissionTopology(v); err != nil {
		return v, err
	}
	if err := reconcileAdmissionEvents(v, floor); err != nil {
		return v, err
	}
	v.records, err = v.files.records()
	if err == nil {
		err = verifyAdmissionPendingCoverage(v.files, v.records)
	}
	return v, err
}

func reconcileAdmissionTopology(v admissionSnapshot) error {
	plan, err := planAdmissionTopology(v.records, v.rows, true)
	if err != nil {
		return err
	}
	for _, change := range plan.changes {
		r, err := v.files.read(change.subject)
		if errors.Is(err, os.ErrNotExist) {
			r = newHeldAdmission(change.subject, change.prior, admissionBuild())
			if err := v.files.write(r); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if equalAdmissionOwner(r.Owner, change.next) && r.Missing == change.missing {
			continue
		}
		peers := unionAdmissionSubjects(nil, plan.peers, change.subject)
		if _, err := prepareAdmissionObservationLocked(v.files, change, peers, plan.all, v.head); err != nil {
			return err
		}
		if err := protectAdmissionPeersLocked(v.files, change.subject, admissionBuild()); err != nil {
			return err
		}
		if err := completeAdmissionObservationLocked(v.files, change.subject); err != nil {
			return err
		}
	}
	return nil
}

func recoverAdmissionPreparations(s Store, v admissionSnapshot, issuing ...admissionFreshGuard) error {
	records, err := v.files.records()
	if err != nil {
		return err
	}
	for _, r := range records {
		if !admissionOperationActive(r.Operation) {
			continue
		}
		if err := recoverAdmissionPreparation(s, v, r, issuing...); err != nil {
			return err
		}
	}
	return nil
}

func recoverAdmissionPreparation(s Store, v admissionSnapshot, r admissionRecord, issuing ...admissionFreshGuard) error {
	// Only an issuing-stack witness may keep this call's proven narrow scope.
	// Otherwise a failed widen may have left an older narrow canonical image
	// beside its identical pointer: protect the full union before completion.
	r, err := protectRecoveredAdmissionPreparation(v, r, issuing...)
	if err != nil {
		return err
	}
	if r.Operation.Kind == "uncertainty" {
		return completeAdmissionObservationLocked(v.files, r.Subject)
	}
	current, err := s.session(r.Subject.Actor)
	matches := err == nil && admissionSubjectOf(current) == r.Subject && !current.Retired && admissionProposal(current) == r.Operation.Proposal
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if matches && r.Operation.Kind == "owner-attachment" {
		if current.Owner == nil {
			return finishUnverifiableAdmission(v.files, r)
		}
		return completeAdmissionOwnerLocked(v.files, current)
	}
	if matches && r.Operation.Kind == "arrival" {
		return recoverPreparedAdmissionArrival(v, r, current)
	}

	peers := admissionPossiblePeers(v)
	view := admissionUnpublishedRecovery{r.Subject, !matches, true, peers}
	if matches {
		// Publication is visible but its event proof was lost. Finish held;
		// never label it unpublished or leave healthy peers behind a guard.
		return finishUnverifiableAdmission(v.files, r)
	}
	return resolveUnpublishedAdmissionLocked(v.files, view, admissionBuild())
}

func protectRecoveredAdmissionPreparation(v admissionSnapshot, r admissionRecord, issuing ...admissionFreshGuard) (admissionRecord, error) {
	var err error
	if len(issuing) == 1 && freshAdmissionGuardMatches(issuing[0], r) {
		r, err = captureFreshAdmissionGuard(v, r)
	} else {
		r.Operation.ScopeAll, r.Operation.Phase = true, "unresolved"
		r, err = captureWideAdmissionGuard(v, r)
	}
	if err != nil {
		return r, err
	}
	return r, protectAdmissionPeersLocked(v.files, r.Subject, admissionBuild())
}

func finishUnverifiableAdmission(files admissionFiles, r admissionRecord) error {
	if err := protectAdmissionPeersLocked(files, r.Subject, admissionBuild()); err != nil {
		return err
	}
	// No initial publication proof is fabricated. Terminal uncertainty is held.
	p, err := files.readPending(r.Operation.Token)
	if err != nil {
		return err
	}
	r.Operation.Kind, r.Operation.Phase = "uncertainty", "complete"
	r.Operation.Proposal = p.recoveryFingerprint()
	r.Available, r.Origin, r.Credential = false, "", ""
	return files.write(r)
}

func admissionPossiblePeers(v admissionSnapshot) []admissionSubject {
	var peers []admissionSubject
	for _, r := range v.records {
		peers = append(peers, r.Subject)
	}
	for _, row := range v.rows {
		peers = unionAdmissionSubjects(peers, []admissionSubject{admissionSubjectOf(row)}, admissionSubject{})
	}
	return peers
}

func admissionPublicationEvent(v admissionSnapshot, r admissionRecord) (admissionCursor, bool, error) {
	start := v.meta.First
	if r.Operation.Before.Epoch == v.meta.Epoch && r.Operation.Before.Sequence >= start {
		start = r.Operation.Before.Sequence + 1
	}
	for n := start; n <= v.meta.Last; n++ {
		event, err := admissionEventAt(v.files.root, v.meta, n)
		if err != nil {
			return admissionCursor{}, false, err
		}
		if event.Event.Type == model.EventSessionRegistered && event.Event.Session.ID == r.Subject.Actor && event.Event.Session.Generation == r.Subject.Generation {
			return admissionCursor{event.Epoch, n, event.Event.ID}, true, nil
		}
	}
	return admissionCursor{}, false, nil
}

// This is a fresh complete locked comparison, not a positive cache. Healthy
// calls reuse that one image instead of rescanning unchanged records in each
// recovery helper. Any pending obligation, topology delta or unknown event takes
// the conservative recovery path above before positive admission evidence exists.
func admissionSnapshotUnchanged(v admissionSnapshot) (bool, error) {
	floor, err := v.files.readCoverage()
	trustworthy := err == nil && floor.coversRemovedPrefix(v.meta)
	if !trustworthy {
		return false, nil
	}
	pending, err := v.files.pending()
	if err != nil {
		return false, err
	}
	if len(pending) != 0 {
		return false, nil
	}
	for _, r := range v.records {
		if admissionOperationActive(r.Operation) {
			return false, nil
		}
	}
	plan, err := planAdmissionTopology(v.records, v.rows, true)
	if err != nil || len(plan.changes) != 0 {
		return false, err
	}
	for n := floor.Through.Sequence + 1; n <= v.meta.Last; n++ {
		event, err := admissionEventAt(v.files.root, v.meta, n)
		if err != nil {
			return false, err
		}
		if isAdmissionRegistration(event) && !admissionKnownRegistration(v.files, event, v.records) {
			return false, nil
		}
	}
	return true, nil
}

func recoverPreparedAdmissionArrival(v admissionSnapshot, r admissionRecord, current model.Session) error {
	at, found, err := admissionPublicationEvent(v, r)
	if err != nil {
		return err
	}
	if !found {
		return finishUnverifiableAdmission(v.files, r)
	}
	// Recovery may finish bookkeeping; only the issuing publication transaction
	// can justify the initial availability grant.
	return completeAdmissionArrivalLocked(v.files, current, admissionPublicationProof{r.Subject, r.Operation.Proposal, at, v.head, false})
}
