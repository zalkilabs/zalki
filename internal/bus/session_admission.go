package bus

import (
	"errors"
	"os"
	"strconv"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const admissionNeedsActivityText = "The chat is not available now. Try again after it is used."

// Both known holds and unavailable evidence after destination lookup bypass the
// old unavailable-reply transaction. Error() is also the exact public MCP text.
type admissionPreAcceptanceError struct {
	reason string
	cause  error
}

func (e *admissionPreAcceptanceError) Error() string { return admissionNeedsActivityText }
func (e *admissionPreAcceptanceError) Unwrap() []error {
	coded := model.NewError(model.CodeUnavailable, "%s", admissionNeedsActivityText)
	if e.cause == nil {
		return []error{coded}
	}
	return []error{coded, e.cause}
}
func admissionFailure(reason string, cause error) error {
	return &admissionPreAcceptanceError{reason, cause}
}
func isAdmissionPreAcceptance(err error) bool {
	var e *admissionPreAcceptanceError
	return errors.As(err, &e)
}

func copyAdmissionOwner(v *model.ProcessRef) *model.ProcessRef {
	if v == nil {
		return nil
	}
	copyValue := *v
	return &copyValue
}
func sameAdmissionOwner(a, b *model.ProcessRef) bool {
	return a != nil && b != nil && validAdmissionOwner(a) && *a == *b
}
func admissionCredential(v model.Session) string { return admissionDigest([]byte(v.KeyHash)) }
func admissionFingerprint(v model.Session) string {
	return model.DeriveUUID("zalki/admission-proposal/v1", v.ID, v.Generation, admissionSubjectOf(v).Profile, admissionCredential(v), admissionOwnerIdentity(v.Owner))
}
func admissionOwnerIdentity(v *model.ProcessRef) string {
	if v == nil {
		return ""
	}
	return model.DeriveUUID("zalki/admission-owner/v1", v.Start, v.Role, model.DeriveUUID("zalki/admission-pid/v1", strconv.Itoa(v.PID)))
}

func newHeldAdmission(subject admissionSubject, owner *model.ProcessRef, build string) admissionRecord {
	return admissionRecord{Schema: admissionSchema, Subject: subject, Build: build, Barrier: newID(), Owner: copyAdmissionOwner(owner)}
}

// currentAdmissionEvidence is supplied only after whole-peer/coverage/unfinished
// operation reconciliation under the lock. The future integration must not equate
// a generation-only hook fence or current journal head with complete evidence.
type currentAdmissionEvidence struct{ verified bool }

func checkAdmissionLocked(files admissionFiles, current model.Session, build string, evidence currentAdmissionEvidence) error {
	if current.Kind != "grok" {
		return nil
	}
	if !evidence.verified {
		return admissionFailure("evidence_unavailable", nil)
	}
	if err := admissionScopeBlockedLocked(files, admissionSubjectOf(current)); err != nil {
		return err
	}
	r, err := files.read(admissionSubjectOf(current))
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	if !r.Available || r.Build != build || r.Missing || !sameAdmissionOwner(r.Owner, current.Owner) || !validAdmissionDigest(current.KeyHash) || current.Retired {
		return admissionFailure("needs_activity", nil)
	}
	return confirmAdmissionAvailable(files)
}

// A visible rename after a failed sync cannot be used as an availability grant
// until its directory durability is verified. This writes no admission record.
func confirmAdmissionAvailable(files admissionFiles) error {
	dir, err := files.directory(false)
	if err == nil {
		err = files.syncDirectory(dir)
	}
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	return nil
}

// Initial publication fingerprint deliberately excludes task, timestamps and
// health/state updates. It binds the exact registration, owner and credential.
func admissionProposal(v model.Session) string {
	return admissionDigest([]byte(admissionFingerprint(v)))
}

func prepareAdmissionArrivalLocked(files admissionFiles, next model.Session, peers []admissionSubject, scopeAll bool, before admissionCursor, build string) (admissionRecord, error) {
	subject := admissionSubjectOf(next)
	if !subject.valid() || next.Retired || !validAdmissionOwner(next.Owner) || !before.valid() {
		return admissionRecord{}, statefile.ErrInvalidData
	}
	old, err := files.read(subject)
	if err == nil {
		if old.Operation != nil && old.Operation.Kind == "arrival" && old.Operation.Proposal == admissionProposal(next) {
			return old, nil
		}
		return admissionRecord{}, model.NewError(model.CodeConflict, "admission proposal already exists")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return admissionRecord{}, err
	}
	r := newHeldAdmission(subject, next.Owner, build)
	phase := "protecting"
	if next.Owner == nil {
		phase = "unresolved"
		scopeAll = true
	}
	r.Operation = &admissionOperation{Token: r.Barrier, Kind: "arrival", Phase: phase, Proposal: admissionProposal(next), Before: before, NextOwner: copyAdmissionOwner(next.Owner), ScopeAll: scopeAll, Peers: append([]admissionSubject{}, peers...)}
	// Full codec and encoded-size check precede all peer writes.
	return r, files.write(r)
}

// An active failed-start guard protects peers even when their own files still
// contain an earlier exemption. Terminal abandoned receipts are not guards.
func admissionScopeBlockedLocked(files admissionFiles, subject admissionSubject) error {
	pending, err := files.pending()
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	for _, p := range pending {
		r, err := files.read(p.Subject)
		if err != nil || !p.matches(r) {
			return admissionFailure("evidence_unavailable", err)
		}
		if !admissionOperationActive(r.Operation) {
			if err := files.finishPending(r); err != nil {
				return admissionFailure("evidence_unavailable", err)
			}
			continue
		}
		if r.Subject == subject || r.Operation.ScopeAll {
			return admissionFailure("needs_activity", nil)
		}
		for _, peer := range r.Operation.Peers {
			if peer == subject {
				return admissionFailure("needs_activity", nil)
			}
		}
	}
	return nil
}

func admissionOperationActive(op *admissionOperation) bool {
	return op != nil && (op.Phase == "unresolved" || op.Phase == "protecting")
}
func admissionHasReceipt(r admissionRecord, token string) bool {
	for _, t := range r.Applied {
		if t == token {
			return true
		}
	}
	return false
}

func applyAdmissionHoldLocked(files admissionFiles, subject admissionSubject, owner *model.ProcessRef, token, build string) error {
	r, err := files.read(subject)
	if errors.Is(err, os.ErrNotExist) {
		r = newHeldAdmission(subject, owner, build)
	} else if err != nil {
		return err
	}
	if admissionHasReceipt(r, token) {
		return nil
	}
	r.Barrier = token
	r.Available, r.Origin, r.Credential = false, "", ""
	r.Applied = append(r.Applied, token)
	return files.write(r)
}

func protectAdmissionPeersLocked(files admissionFiles, subject admissionSubject, build string) error {
	r, err := files.read(subject)
	if err != nil {
		return err
	}
	if !admissionOperationActive(r.Operation) {
		return nil
	}
	if r.Operation.Phase == "unresolved" {
		return admissionFailure("evidence_unavailable", nil)
	}
	for _, peer := range r.Operation.Peers {
		if err := applyAdmissionHoldLocked(files, peer, r.Operation.NextOwner, r.Operation.Token, build); err != nil {
			return err
		}
	}
	return nil
}

// A proposal/event cursor is positive publication evidence, not authority to
// overwrite a later barrier. Suffix/topology verification is a separate input.
type admissionPublicationProof struct {
	subject          admissionSubject
	fingerprint      string
	at               admissionCursor
	through          admissionCursor
	intervalVerified bool
}

func completeAdmissionArrivalLocked(files admissionFiles, current model.Session, proof admissionPublicationProof) error {
	r, err := files.read(proof.subject)
	if err != nil {
		return err
	}
	if r.Operation == nil || r.Operation.Kind != "arrival" {
		return statefile.ErrInvalidData
	}
	if !admissionOperationActive(r.Operation) {
		return nil
	}
	if proof.fingerprint != r.Operation.Proposal || !proof.at.valid() || proof.at == (admissionCursor{}) {
		return statefile.ErrInvalidData
	}
	if err := admissionPeersProtected(files, r.Operation); err != nil {
		return err
	}
	r.Publication = &admissionPublication{Fingerprint: proof.fingerprint, At: proof.at}
	r.Operation.Phase = "complete"
	if canGrantAdmissionPublication(r, current, proof) {
		r.Available, r.Origin, r.Credential = true, "publication", admissionCredential(current)
		r.Owner = copyAdmissionOwner(current.Owner)
		r.Checkpoint = proof.through
	}
	return files.write(r)
}

func canGrantAdmissionPublication(r admissionRecord, current model.Session, proof admissionPublicationProof) bool {
	return !r.Available && r.Barrier == r.Operation.Token && !current.Retired && admissionSubjectOf(current) == r.Subject && current.Owner != nil && sameAdmissionOwner(current.Owner, r.Operation.NextOwner) && admissionProposal(current) == proof.fingerprint && proof.intervalVerified && proof.through.valid() && proof.through.covers(proof.at)
}

func admissionPeersProtected(files admissionFiles, op *admissionOperation) error {
	for _, peer := range op.Peers {
		r, err := files.read(peer)
		if err != nil {
			return err
		}
		if !admissionHasReceipt(r, op.Token) {
			return admissionFailure("evidence_unavailable", nil)
		}
	}
	return nil
}

// CompleteScope includes the original observed groups and retained subjects,
// never just B's latest owner. False means no terminal transition is allowed.
type admissionUnpublishedRecovery struct {
	subject           admissionSubject
	publicationAbsent bool
	completeScope     bool
	peers             []admissionSubject
}

func resolveUnpublishedAdmissionLocked(files admissionFiles, view admissionUnpublishedRecovery, build string) error {
	r, err := files.read(view.subject)
	if err != nil {
		return err
	}
	if !admissionOperationActive(r.Operation) {
		return nil
	}
	if !view.publicationAbsent || !view.completeScope {
		return admissionFailure("evidence_unavailable", nil)
	}
	r.Operation.Peers = unionAdmissionSubjects(r.Operation.Peers, view.peers, r.Subject)
	r.Operation.Phase = "protecting"
	if err := files.write(r); err != nil {
		return err
	}
	if err := protectAdmissionPeersLocked(files, r.Subject, build); err != nil {
		return err
	}
	// Reload: do not accidentally undo a peer's or caller's newer state.
	r, err = files.read(view.subject)
	if err != nil {
		return err
	}
	if err := admissionPeersProtected(files, r.Operation); err != nil {
		return err
	}
	r.Operation.Phase = "abandoned-unpublished"
	if r.Operation.Kind == "arrival" {
		r.Missing = true
	}
	return files.write(r)
}

func unionAdmissionSubjects(a, b []admissionSubject, exclude admissionSubject) []admissionSubject {
	seen := map[admissionSubject]bool{}
	var out []admissionSubject
	for _, group := range [][]admissionSubject{a, b} {
		for _, s := range group {
			if s != exclude && !seen[s] {
				out = append(out, s)
				seen[s] = true
			}
		}
	}
	return out
}

// Issuance-only witness. Authentication, call expiry and proof ownership remain
// independent prerequisites. No helper may synthesize this for an old proof.
type admissionActivityWitness struct {
	subject    admissionSubject
	owner      *model.ProcessRef
	credential string
	barrier    string
}

func captureAdmissionActivity(current model.Session, barrier string) admissionActivityWitness {
	return admissionActivityWitness{admissionSubjectOf(current), copyAdmissionOwner(current.Owner), admissionCredential(current), barrier}
}

func clearAdmissionLocked(files admissionFiles, witness admissionActivityWitness, current model.Session, at admissionCursor, build string) error {
	if !validAdmissionActivity(witness, current, at) {
		return admissionFailure("evidence_unavailable", nil)
	}
	if err := admissionScopeBlockedLocked(files, witness.subject); err != nil {
		return err
	}
	r, err := files.read(witness.subject)
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	if r.Barrier != witness.barrier || admissionOperationActive(r.Operation) {
		return admissionFailure("needs_activity", nil)
	}
	// Healthy repeated external calls still reconcile evidence, but need no
	// durable clear. Preserve the existing origin/checkpoint and replay receipts.
	if r.Available && r.Build == build && !r.Missing && sameAdmissionOwner(r.Owner, current.Owner) && validAdmissionDigest(current.KeyHash) {
		return confirmAdmissionAvailable(files)
	}
	r.Available, r.Origin, r.Credential = true, "activity", admissionCredential(current)
	r.Build, r.Owner, r.Checkpoint, r.Missing = build, copyAdmissionOwner(current.Owner), at, false
	if err := files.write(r); err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	return nil
}

func validAdmissionActivity(w admissionActivityWitness, current model.Session, at admissionCursor) bool {
	return w.subject == admissionSubjectOf(current) && !current.Retired && sameAdmissionOwner(w.owner, current.Owner) && w.credential == admissionCredential(current) && at.valid() && at != (admissionCursor{})
}
