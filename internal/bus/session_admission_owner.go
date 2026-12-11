package bus

import (
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

func equalAdmissionOwner(a, b *model.ProcessRef) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// A native hook may capture a preimage, but that is not authenticated activity.
// This comparison fences same-generation owner/profile/key/barrier changes.
func matchesAdmissionPreimage(w admissionActivityWitness, current model.Session, r admissionRecord) bool {
	return w.subject == admissionSubjectOf(current) && w.subject == r.Subject && equalAdmissionOwner(w.owner, current.Owner) && w.credential == admissionCredential(current) && w.barrier == r.Barrier
}

func prepareAdmissionOwnerLocked(files admissionFiles, w admissionActivityWitness, current, next model.Session, peers []admissionSubject, before admissionCursor) (admissionRecord, error) {
	r, err := files.read(admissionSubjectOf(current))
	if err != nil {
		return admissionRecord{}, err
	}
	if !matchesAdmissionPreimage(w, current, r) || admissionSubjectOf(next) != r.Subject || current.Retired || next.Retired || !before.valid() || !validAdmissionOwner(next.Owner) {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	if equalAdmissionOwner(current.Owner, next.Owner) {
		return r, nil
	}
	if admissionOperationActive(r.Operation) {
		return admissionRecord{}, admissionFailure("evidence_unavailable", nil)
	}
	token := newID()
	phase := "protecting"
	scopeAll := false
	if next.Owner == nil {
		phase = "unresolved"
		scopeAll = true
	}
	r.Operation = &admissionOperation{Token: token, Kind: "owner-attachment", Phase: phase, Proposal: admissionProposal(next), Before: before, PriorOwner: copyAdmissionOwner(current.Owner), NextOwner: copyAdmissionOwner(next.Owner), ScopeAll: scopeAll, Peers: append([]admissionSubject{}, peers...)}
	r.Barrier, r.Available, r.Origin, r.Credential = token, false, "", ""
	return r, files.write(r)
}

func completeAdmissionOwnerLocked(files admissionFiles, current model.Session) error {
	r, err := files.read(admissionSubjectOf(current))
	if err != nil {
		return err
	}
	if r.Operation == nil || r.Operation.Kind != "owner-attachment" {
		return statefile.ErrInvalidData
	}
	if !admissionOperationActive(r.Operation) {
		return nil
	}
	if current.Owner == nil || current.Retired || !sameAdmissionOwner(current.Owner, r.Operation.NextOwner) || admissionProposal(current) != r.Operation.Proposal {
		return admissionFailure("evidence_unavailable", nil)
	}
	if err := admissionPeersProtected(files, r.Operation); err != nil {
		return err
	}
	// Owner publication never grants availability or changes a later barrier.
	r.Operation.Phase = "complete"
	r.Owner = copyAdmissionOwner(current.Owner)
	return files.write(r)
}
