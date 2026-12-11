package bus

import (
	"github.com/zalkilabs/zalki/internal/procwatch"
	"os"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func admissionRecordsFor(sessions ...model.Session) []admissionRecord {
	records := make([]admissionRecord, 0, len(sessions))
	for _, s := range sessions {
		records = append(records, newHeldAdmission(admissionSubjectOf(s), s.Owner, admissionTestBuild))
	}
	return records
}
func admissionContains(subjects []admissionSubject, want admissionSubject) bool {
	for _, s := range subjects {
		if s == want {
			return true
		}
	}
	return false
}

func TestAdmissionTopologyDetectsPeerOwnerMoveAndPreservesControl(t *testing.T) {
	a, b, c := admissionTestSession(), admissionTestSession(), admissionTestSession()
	control, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	c.Owner = &model.ProcessRef{PID: control.PID, Start: control.Start, Role: "client"}
	prior := admissionRecordsFor(a, b, c)
	b.Owner = &model.ProcessRef{PID: 2345, Start: "second-process", Role: "client"}
	plan, err := planAdmissionTopology(prior, []model.Session{a, b, c}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.changes) != 1 || plan.all || !admissionContains(plan.peers, admissionSubjectOf(a)) || admissionContains(plan.peers, admissionSubjectOf(c)) {
		t.Fatalf("wrong owner scope: %+v", plan)
	}
	if plan.changes[0].prior.PID != 1234 || plan.changes[0].next.PID != 2345 {
		t.Fatal("lost observed prior/next owner")
	}
	// A subsequent move cannot mutate the saved observation needed by recovery.
	b.Owner.PID = 9999
	if plan.changes[0].next.PID != 2345 {
		t.Fatal("scope aliases mutable owner")
	}
}

func TestAdmissionTopologyUnknownPeerOrIncompleteScanIsNotSafe(t *testing.T) {
	a, b := admissionTestSession(), admissionTestSession()
	known := admissionRecordsFor(a)
	if _, err := planAdmissionTopology(known, []model.Session{a, b}, false); !isAdmissionPreAcceptance(err) {
		t.Fatal("incomplete enumeration accepted")
	}
	plan, err := planAdmissionTopology(known, []model.Session{a, b}, true)
	if err != nil || !plan.all || !admissionContains(plan.peers, admissionSubjectOf(a)) {
		t.Fatal("unexplained peer narrowed by current owner")
	}
}

func TestAdmissionTopologyObservedMissingIsNotRepeated(t *testing.T) {
	a, b := admissionTestSession(), admissionTestSession()
	known := admissionRecordsFor(a, b)
	plan, err := planAdmissionTopology(known, []model.Session{a}, true)
	if err != nil || len(plan.changes) != 1 || !plan.changes[0].missing {
		t.Fatal("missing peer ignored")
	}
	// Only after protecting the saved scope may integration persist Missing.
	known[1].Missing = true
	plan, err = planAdmissionTopology(known, []model.Session{a}, true)
	if err != nil || len(plan.changes) != 0 {
		t.Fatal("unchanged missing observation caused recurring hold")
	}
}

func TestAdmissionUnchangedNilOwnerObservationIsNotFreshUncertainty(t *testing.T) {
	a := admissionTestSession()
	a.Owner = nil
	held := newHeldAdmission(admissionSubjectOf(a), nil, admissionTestBuild)
	plan, err := planAdmissionTopology([]admissionRecord{held}, []model.Session{a}, true)
	if err != nil || len(plan.changes) != 0 {
		t.Fatal("unchanged nonpositive observation repeatedly invalidated peers")
	}
	// This is not positive owner/availability evidence for the unknown chat.
	f := admissionTestFiles(t)
	if err := f.write(held); err != nil {
		t.Fatal(err)
	}
	admissionAvailable(t, f, a, false)
}
