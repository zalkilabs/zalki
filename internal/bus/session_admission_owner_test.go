package bus

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestAdmissionOwnerAttachmentPreservesHoldAndProtectsPeers(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	prior := admissionWriteHeld(t, f, b)
	next := b
	next.Owner = &model.ProcessRef{PID: 2345, Start: "next-owner", Role: "client"}
	op, err := prepareAdmissionOwnerLocked(f, captureAdmissionActivity(b, prior.Barrier), b, next, []admissionSubject{admissionSubjectOf(a)}, admissionTestCursor(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := completeAdmissionOwnerLocked(f, next); err == nil {
		t.Fatal("owner exposed before peer protection")
	}
	admissionAvailable(t, f, a, false)
	if err := protectAdmissionPeersLocked(f, op.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := completeAdmissionOwnerLocked(f, next); err != nil {
		t.Fatal(err)
	}
	admissionAvailable(t, f, a, false)
	admissionAvailable(t, f, next, false)
	admissionActivate(t, f, next, admissionTestCursor(3))
	admissionAvailable(t, f, next, true)
}

func TestAdmissionOwnerPreimageFencesSameGenerationChanges(t *testing.T) {
	for _, change := range []string{"owner", "credential", "barrier"} {
		t.Run(change, func(t *testing.T) {
			f := admissionTestFiles(t)
			b := admissionTestSession()
			r := admissionWriteHeld(t, f, b)
			w := captureAdmissionActivity(b, r.Barrier)
			switch change {
			case "owner":
				b.Owner = &model.ProcessRef{PID: 2345, Start: "changed", Role: "client"}
			case "credential":
				b.KeyHash = admissionDigest([]byte("changed"))
			case "barrier":
				if err := applyAdmissionHoldLocked(f, r.Subject, b.Owner, newID(), admissionTestBuild); err != nil {
					t.Fatal(err)
				}
			}
			next := b
			next.Owner = &model.ProcessRef{PID: 3456, Start: "desired", Role: "client"}
			if _, err := prepareAdmissionOwnerLocked(f, w, b, next, nil, admissionTestCursor(1)); err == nil {
				t.Fatal("stale preimage changed owner operation")
			}
		})
	}
}

func TestAdmissionMissingOwnerDefersAndGuardCanFinish(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	r := admissionWriteHeld(t, f, b)
	next := b
	next.Owner = nil
	pending, err := prepareAdmissionOwnerLocked(f, captureAdmissionActivity(b, r.Barrier), b, next, nil, admissionTestCursor(1))
	if err != nil || pending.Operation.Phase != "unresolved" {
		t.Fatal("owner loss published availability")
	}
	admissionAvailable(t, f, a, false)
	if err := completeAdmissionOwnerLocked(f, next); err == nil {
		t.Fatal("nil owner completion accepted")
	}
	view := admissionUnpublishedRecovery{pending.Subject, true, true, []admissionSubject{admissionSubjectOf(a)}}
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	admissionAvailable(t, f, a, true)
}
