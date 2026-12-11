package bus

import "github.com/zalkilabs/zalki/internal/model"

// Exists only on the issuing locked stack. It cannot be recovered from disk or
// manufactured from a later authentication. Persistent format stays unchanged.
type admissionFreshGuard struct {
	subject         admissionSubject
	token, proposal string
}

func freshAdmissionGuardMatches(fresh admissionFreshGuard, r admissionRecord) bool {
	return fresh.token != "" && fresh.subject == r.Subject && r.Operation != nil && admissionOperationActive(r.Operation) && nativeAdmissionConflictOperation(r.Operation) && fresh.token == r.Operation.Token && fresh.proposal == r.Operation.Proposal
}

func captureFreshAdmissionGuard(v admissionSnapshot, r admissionRecord) (admissionRecord, error) {
	previous := model.Session{ID: r.Subject.Actor, Kind: r.Subject.Kind, NativeID: r.Subject.Native, Generation: r.Subject.Generation, Owner: copyAdmissionOwner(r.Operation.PriorOwner)}
	next := previous
	next.Owner = copyAdmissionOwner(r.Operation.NextOwner)
	peers, all := registrationAdmissionPeers(v, next, previous, true)
	r.Operation.Peers = unionAdmissionSubjects(r.Operation.Peers, peers, r.Subject)
	r.Operation.ScopeAll, r.Operation.Phase = all, "protecting"
	return r, v.files.write(r)
}
