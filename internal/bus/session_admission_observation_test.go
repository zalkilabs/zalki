package bus

import (
	"github.com/zalkilabs/zalki/internal/model"
	"testing"
)

func TestAdmissionObservedOwnerUpdateDoesNotCreateRecurringGuard(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	admissionWriteHeld(t, f, b)
	moved := b
	moved.Owner = &model.ProcessRef{PID: 2345, Start: "observed-Q", Role: "client"}
	change := admissionOwnerChange{admissionSubjectOf(b), b.Owner, moved.Owner, false}
	op, err := prepareAdmissionObservationLocked(f, change, []admissionSubject{admissionSubjectOf(a)}, false, admissionTestCursor(2))
	if err != nil {
		t.Fatal(err)
	}
	if err := completeAdmissionObservationLocked(f, op.Subject); err == nil {
		t.Fatal("observation blessed before peer protection")
	}
	if err := protectAdmissionPeersLocked(f, op.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := completeAdmissionObservationLocked(f, op.Subject); err != nil {
		t.Fatal(err)
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	records, err := f.records()
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planAdmissionTopology(records, []model.Session{a, moved}, true)
	if err != nil || len(plan.changes) != 0 {
		t.Fatal("unchanged observed owner created recurring hold")
	}
	admissionAvailable(t, f, a, true)
	admissionAvailable(t, f, moved, false)
}

func TestAdmissionInterruptedObservationRetainsBothCapturedGroups(t *testing.T) {
	f := admissionTestFiles(t)
	b := admissionTestSession()
	admissionWriteHeld(t, f, b)
	q := &model.ProcessRef{PID: 2345, Start: "Q", Role: "client"}
	change := admissionOwnerChange{admissionSubjectOf(b), b.Owner, q, false}
	op, err := prepareAdmissionObservationLocked(f, change, nil, false, admissionTestCursor(1))
	if err != nil {
		t.Fatal(err)
	}
	q.PID = 9999
	saved := admissionRead(t, f, b)
	if saved.Operation.PriorOwner.PID != 1234 || saved.Operation.NextOwner.PID != 2345 {
		t.Fatal("captured scope overwritten")
	}
	if err := protectAdmissionPeersLocked(f, op.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := completeAdmissionObservationLocked(f, op.Subject); err != nil {
		t.Fatal(err)
	}
	current := b
	current.Owner = &model.ProcessRef{PID: 3456, Start: "R", Role: "client"}
	plan, err := planAdmissionTopology([]admissionRecord{admissionRead(t, f, b)}, []model.Session{current}, true)
	if err != nil || len(plan.changes) != 1 || plan.changes[0].prior.PID != 2345 || plan.changes[0].next.PID != 3456 {
		t.Fatal("lost Q->R after interrupted P->Q observation")
	}
}
