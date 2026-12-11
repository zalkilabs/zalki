package bus

import (
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// This plan is captured BEFORE updating observations. Recovery must retain its
// previous+next groups and union possible peers, not rederive scope from B's
// latest row. It cannot reveal wholly unobserved rc.13 owner history.
type admissionOwnerChange struct {
	subject admissionSubject
	prior   *model.ProcessRef
	next    *model.ProcessRef
	missing bool
}
type admissionTopologyPlan struct {
	changes []admissionOwnerChange
	peers   []admissionSubject
	all     bool
}

func planAdmissionTopology(records []admissionRecord, current []model.Session, complete bool) (admissionTopologyPlan, error) {
	if !complete {
		return admissionTopologyPlan{}, admissionFailure("evidence_unavailable", nil)
	}
	known, err := admissionTopologyKnown(records)
	if err != nil {
		return admissionTopologyPlan{}, err
	}
	rows, err := admissionTopologyRows(current)
	if err != nil {
		return admissionTopologyPlan{}, err
	}
	plan := admissionTopologyChanges(known, rows)
	plan.peers = admissionTopologyPeers(plan, known, rows)
	return plan, nil
}
func admissionTopologyKnown(records []admissionRecord) (map[admissionSubject]admissionRecord, error) {
	known := map[admissionSubject]admissionRecord{}
	for _, r := range records {
		if err := r.validate(); err != nil {
			return nil, err
		}
		if _, exists := known[r.Subject]; exists {
			return nil, statefile.ErrInvalidData
		}
		known[r.Subject] = r
	}
	return known, nil
}
func admissionTopologyRows(current []model.Session) (map[admissionSubject]model.Session, error) {
	rows := map[admissionSubject]model.Session{}
	for _, v := range current {
		if v.Kind != "grok" {
			continue
		}
		subject := admissionSubjectOf(v)
		if !subject.valid() {
			return nil, statefile.ErrInvalidData
		}
		if _, exists := rows[subject]; exists {
			return nil, statefile.ErrInvalidData
		}
		rows[subject] = v
	}
	return rows, nil
}
func admissionTopologyChanges(known map[admissionSubject]admissionRecord, rows map[admissionSubject]model.Session) admissionTopologyPlan {
	plan := admissionTopologyPlan{}
	for subject, r := range known {
		v, exists := rows[subject]
		if !exists {
			if !r.Missing {
				plan.changes = append(plan.changes, admissionOwnerChange{subject, copyAdmissionOwner(r.Owner), nil, true})
			}
			continue
		}
		if r.Missing || !equalAdmissionOwner(r.Owner, v.Owner) {
			plan.changes = append(plan.changes, admissionOwnerChange{subject, copyAdmissionOwner(r.Owner), copyAdmissionOwner(v.Owner), false})
		}
	}
	for subject, v := range rows {
		if _, exists := known[subject]; !exists {
			plan.changes = append(plan.changes, admissionOwnerChange{subject, nil, copyAdmissionOwner(v.Owner), false})
		}
	}
	for _, change := range plan.changes {
		if change.prior == nil || (!change.missing && change.next == nil) {
			plan.all = true
		}
	}
	return plan
}

func admissionTopologyPeers(plan admissionTopologyPlan, known map[admissionSubject]admissionRecord, rows map[admissionSubject]model.Session) []admissionSubject {
	var peers []admissionSubject
	for subject, r := range known {
		if plan.all || admissionGroupChanged(subject, r.Owner, plan.changes) {
			peers = append(peers, subject)
		}
	}
	for subject, v := range rows {
		if plan.all || admissionGroupChanged(subject, v.Owner, plan.changes) {
			peers = unionAdmissionSubjects(peers, []admissionSubject{subject}, admissionSubject{})
		}
	}
	return peers
}
func admissionGroupChanged(subject admissionSubject, owner *model.ProcessRef, changes []admissionOwnerChange) bool {
	if len(changes) != 0 && (owner == nil || processLiveness(owner) != model.LivenessAlive) {
		return true
	}
	for _, change := range changes {
		if subject.Profile == change.subject.Profile && (sameAdmissionOwner(owner, change.prior) || sameAdmissionOwner(owner, change.next)) {
			return true
		}
	}
	return false
}
