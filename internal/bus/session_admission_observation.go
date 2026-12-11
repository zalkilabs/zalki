package bus

import (
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A topology observation is not a native owner update or an availability grant.
// Keep the observed prior/next scope until protection completes, even if an old
// writer moves the peer again meanwhile. Subsequent observations then see Q->R.
func prepareAdmissionObservationLocked(files admissionFiles, change admissionOwnerChange, peers []admissionSubject, scopeAll bool, before admissionCursor) (admissionRecord, error) {
	r, err := files.read(change.subject)
	if err != nil {
		return admissionRecord{}, err
	}
	if !equalAdmissionOwner(r.Owner, change.prior) || admissionOperationActive(r.Operation) || !before.valid() {
		return admissionRecord{}, admissionFailure("evidence_unavailable", nil)
	}
	token := newID()
	proposal := admissionDigest([]byte(admissionOwnerIdentity(change.next)))
	r.Operation = &admissionOperation{Token: token, Kind: "uncertainty", Phase: "protecting", Proposal: proposal, Before: before, PriorOwner: copyAdmissionOwner(change.prior), NextOwner: copyAdmissionOwner(change.next), NextMissing: change.missing, ScopeAll: scopeAll, Peers: append([]admissionSubject{}, peers...)}
	r.Barrier, r.Available, r.Origin, r.Credential = token, false, "", ""
	return r, files.write(r)
}

func completeAdmissionObservationLocked(files admissionFiles, subject admissionSubject) error {
	r, err := files.read(subject)
	if err != nil {
		return err
	}
	if r.Operation == nil || r.Operation.Kind != "uncertainty" {
		return statefile.ErrInvalidData
	}
	if !admissionOperationActive(r.Operation) {
		return nil
	}
	if err := admissionPeersProtected(files, r.Operation); err != nil {
		return err
	}
	r.Owner = copyAdmissionOwner(r.Operation.NextOwner)
	if nativeAdmissionConflictOperation(r.Operation) {
		r.Owner = copyAdmissionOwner(r.Operation.PriorOwner)
	}
	r.Missing = r.Operation.NextMissing
	r.Operation.Phase = "complete"
	return files.write(r)
}
