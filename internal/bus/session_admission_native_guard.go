package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

type admissionOwnerEntry int

const (
	admissionExternalOwner admissionOwnerEntry = iota
	admissionNewArrivalOwner
	admissionExistingArrivalOwner
	admissionCompletionOwner
	admissionHookOwner
)

// Native evidence is consumed once at each locked entry. A known observation
// must acquire a durable recovery obligation before any whole-scope scan.
func observeGuardedAdmissionOwner(s Store, current model.Session, entry admissionOwnerEntry, fresh *admissionFreshGuard) (*model.ProcessRef, bool, error) {
	owner, nativeErr := s.observeAdmissionOwner(current)
	parsed := observedAdmissionOwnerConflict(nativeErr)
	arrival := entry == admissionNewArrivalOwner || entry == admissionExistingArrivalOwner
	if nativeErr != nil && !parsed && !arrival {
		if entry == admissionHookOwner {
			return nil, false, nil
		}
		return nil, false, admissionFailure("native_read_unavailable", nativeErr)
	}
	if entry == admissionHookOwner && owner == nil && !parsed {
		return nil, false, nil // A start/resume hook can precede its native row.
	}
	conflict := admissionOwnerNeedsGuard(current, owner, nativeErr, entry)
	if conflict {
		if err := guardAdmissionNativeObservation(s, current, owner, entry == admissionNewArrivalOwner, fresh); err != nil {
			return owner, true, admissionFailure("native_guard_unavailable", errors.Join(nativeErr, err))
		}
	}
	return owner, conflict, nativeErr
}

func admissionOwnerNeedsGuard(current model.Session, owner *model.ProcessRef, nativeErr error, entry admissionOwnerEntry) bool {
	if observedAdmissionOwnerConflict(nativeErr) {
		return true
	}
	if (entry == admissionNewArrivalOwner || entry == admissionExistingArrivalOwner) && (nativeErr != nil || owner == nil) {
		return true
	}
	return entry != admissionNewArrivalOwner && nativeErr == nil && !sameAdmissionOwner(owner, current.Owner)
}

func guardAdmissionNativeObservation(s Store, current model.Session, observed *model.ProcessRef, arrival bool, fresh *admissionFreshGuard) error {
	files := admissionFilesFor(s)
	if err := prepareAdmissionDirectories(files); err != nil {
		return err
	}
	if fresh.token != "" {
		r, err := files.read(fresh.subject)
		if err != nil {
			return err
		}
		if freshAdmissionGuardMatches(*fresh, r) && fresh.proposal == nativeAdmissionConflictProposal(current.Owner, observed) {
			return nil
		}
		*fresh = admissionFreshGuard{} // Conflicting re-read keeps recovery all-scope.
	}
	covered, err := widenPendingAdmissionGuard(files)
	if err != nil || covered {
		return err
	}
	if arrival {
		current.Owner = nil
		_, err := prepareAdmissionArrivalLocked(files, current, nil, true, admissionCursor{}, admissionBuild())
		return err
	}
	return prepareWideNativeAdmissionGuard(files, current, observed, fresh)
}

// Never replace the terminal preimage of an orphan pointer. That pointer already
// refuses all new Grok attempts; complete recovery will protect the full scope.
// An active operation keeps its token/proposal/receipts while its scope widens.
func widenPendingAdmissionGuard(files admissionFiles) (bool, error) {
	pending, err := files.pending()
	if err != nil {
		return false, err
	}
	for _, p := range pending {
		r, err := files.read(p.Subject)
		if err != nil {
			return true, err
		}
		if !p.matches(r) {
			return true, nil
		}
		if admissionOperationActive(r.Operation) {
			r.Operation.ScopeAll, r.Operation.Phase = true, "unresolved"
			return true, files.write(r)
		}
		if err := files.finishPending(r); err != nil {
			return false, err
		}
	}
	return false, nil
}

func prepareWideNativeAdmissionGuard(files admissionFiles, current model.Session, observed *model.ProcessRef, fresh *admissionFreshGuard) error {
	subject := admissionSubjectOf(current)
	r, err := files.read(subject)
	narrow := err == nil && !r.Missing && equalAdmissionOwner(r.Owner, current.Owner)
	if errors.Is(err, os.ErrNotExist) {
		r = newHeldAdmission(subject, current.Owner, admissionBuild())
	} else if err != nil {
		return err
	}
	proposal := nativeAdmissionConflictProposal(current.Owner, observed)
	if !r.Available && r.Operation != nil && !admissionOperationActive(r.Operation) && r.Operation.Proposal == proposal && equalAdmissionOwner(r.Owner, current.Owner) {
		return nil // The identical observation cannot rehold a peer already used.
	}
	token := newID()
	r.Owner = copyAdmissionOwner(current.Owner) // Core comparison remains separate.
	r.Barrier, r.Available, r.Origin, r.Credential = token, false, "", ""
	r.Operation = &admissionOperation{Token: token, Kind: "uncertainty", Phase: "unresolved", Proposal: proposal, PriorOwner: copyAdmissionOwner(current.Owner), NextOwner: copyAdmissionOwner(observed), ScopeAll: true}
	if err := files.write(r); err != nil {
		return err
	}
	if narrow {
		*fresh = admissionFreshGuard{r.Subject, token, proposal}
	}
	return nil
}

// Only a complete locked membership image may resolve a wide guard. The union
// retains captured peers and every current/retained subject, including ownerless
// rows. Protection precedes the terminal transition even if the caller vanished.
func captureWideAdmissionGuard(v admissionSnapshot, r admissionRecord) (admissionRecord, error) {
	if r.Operation.Phase != "unresolved" {
		return r, nil
	}
	r.Operation.Peers = unionAdmissionSubjects(r.Operation.Peers, admissionPossiblePeers(v), r.Subject)
	r.Operation.Phase = "protecting"
	return r, v.files.write(r)
}
