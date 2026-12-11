package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

// Only orphan obligations are resolved here. A matching original preparation
// still needs the integration's core-publication proof and suffix reconciliation.
// This helper must precede fresh admission mutations, not accepted-ID replay.
func recoverAdmissionOrphansLocked(files admissionFiles, current []model.Session, complete bool, build string) error {
	if !complete {
		return admissionFailure("evidence_unavailable", nil)
	}
	rows, err := admissionTopologyRows(current)
	if err != nil {
		return err
	}
	pending, err := files.pending()
	if err != nil {
		return err
	}
	records, err := files.records()
	if err != nil {
		return err
	}
	var scope []admissionSubject
	for _, r := range records {
		scope = append(scope, r.Subject)
	}
	for subject := range rows {
		scope = unionAdmissionSubjects(scope, []admissionSubject{subject}, admissionSubject{})
	}
	for _, p := range pending {
		scope = unionAdmissionSubjects(scope, []admissionSubject{p.Subject}, admissionSubject{})
	}
	for _, p := range pending {
		if err := recoverAdmissionOrphanLocked(files, p, rows, scope, build); err != nil {
			return err
		}
	}
	return nil
}

func recoverAdmissionOrphanLocked(files admissionFiles, p admissionPending, rows map[admissionSubject]model.Session, scope []admissionSubject, build string) error {
	r, done, err := readAdmissionOrphan(files, p, build)
	if err != nil || done {
		return err
	}

	// Capture/extend the conservative scope before touching any peer. Preserve
	// publication proof, prior receipts and later barriers already protected by T.
	peers := unionAdmissionSubjects(nil, scope, p.Subject)
	prior := copyAdmissionOwner(r.Owner)
	if r.Operation != nil && r.Operation.Token == p.Token {
		peers = unionAdmissionSubjects(r.Operation.Peers, peers, p.Subject)
		prior = copyAdmissionOwner(r.Operation.PriorOwner)
	}
	v, present := rows[p.Subject]
	r.Operation = &admissionOperation{Token: p.Token, Kind: "uncertainty", Phase: "protecting", Proposal: p.recoveryFingerprint(), Before: r.Checkpoint, PriorOwner: prior, NextOwner: copyAdmissionOwner(v.Owner), NextMissing: !present, ScopeAll: true, Peers: peers}
	if !admissionHasReceipt(r, p.Token) {
		r.Barrier, r.Available, r.Origin, r.Credential = p.Token, false, "", ""
		r.Applied = append(r.Applied, p.Token)
	}
	if err := files.write(r); err != nil {
		return err
	}
	if err := protectAdmissionOrphanPeers(files, peers, rows, p.Token, build); err != nil {
		return err
	}
	r, err = files.read(p.Subject)
	if err != nil {
		return err
	}
	if err := admissionPeersProtected(files, r.Operation); err != nil {
		return err
	}
	r.Owner, r.Missing = copyAdmissionOwner(v.Owner), !present
	r.Operation.Phase = "abandoned-unpublished"
	return files.write(r)
}

func protectAdmissionOrphanPeers(files admissionFiles, peers []admissionSubject, rows map[admissionSubject]model.Session, token, build string) error {
	for _, peer := range peers {
		v := rows[peer]
		if err := applyAdmissionHoldLocked(files, peer, v.Owner, token, build); err != nil {
			return err
		}
	}
	return nil
}

func readAdmissionOrphan(files admissionFiles, p admissionPending, build string) (admissionRecord, bool, error) {
	r, err := files.read(p.Subject)
	switch {
	case errors.Is(err, os.ErrNotExist) && p.Absent:
		r = newHeldAdmission(p.Subject, nil, build)
	case err != nil:
		return r, false, err
	case p.matches(r):
		if !admissionOperationActive(r.Operation) {
			return r, true, files.finishPending(r)
		}
		if r.Operation.Kind != "uncertainty" || r.Operation.Proposal != p.recoveryFingerprint() {
			return r, true, nil // Original prepared operation; no guessed publication result.
		}
	case !p.matchesPreimage(r):
		return r, false, admissionFailure("evidence_unavailable", nil)
	}
	return r, false, nil
}
