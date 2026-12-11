package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

const admissionTestBuild = "candidate-test-build"

func admissionTestSession() model.Session {
	native := newID()
	return model.Session{Schema: 1, Kind: "grok", ID: "grok:" + native, NativeID: native, Generation: newID(), NativeConfigDir: "/fixture/grok", KeyHash: admissionDigest([]byte(newID())), Owner: &model.ProcessRef{PID: 1234, Start: "process-one", Role: "client"}}
}
func admissionTestCursor(seq uint64) admissionCursor {
	return admissionCursor{Epoch: "00000000-0000-4000-8000-000000000001", Sequence: seq, EventID: model.DeriveUUID("admission-test-event", stringTestSequence(seq))}
}
func stringTestSequence(seq uint64) string { return strconv.FormatUint(seq, 10) }
func admissionTestFiles(t *testing.T) admissionFiles {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	return admissionFilesFor(StoreAt(root))
}
func admissionWriteHeld(t *testing.T, f admissionFiles, v model.Session) admissionRecord {
	t.Helper()
	r := newHeldAdmission(admissionSubjectOf(v), v.Owner, admissionTestBuild)
	if err := f.write(r); err != nil {
		t.Fatal(err)
	}
	return r
}
func admissionRead(t *testing.T, f admissionFiles, v model.Session) admissionRecord {
	t.Helper()
	r, err := f.read(admissionSubjectOf(v))
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func admissionActivate(t *testing.T, f admissionFiles, v model.Session, at admissionCursor) {
	t.Helper()
	r := admissionRead(t, f, v)
	if err := clearAdmissionLocked(f, captureAdmissionActivity(v, r.Barrier), v, at, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
}
func admissionAvailable(t *testing.T, f admissionFiles, v model.Session, want bool) {
	t.Helper()
	err := checkAdmissionLocked(f, v, admissionTestBuild, currentAdmissionEvidence{true})
	if (err == nil) != want {
		t.Fatalf("availability=%v, want %v: %v", err == nil, want, err)
	}
}

func TestAdmissionErrorKeepsExactTextAndClassifiesUncertainty(t *testing.T) {
	for _, cause := range []error{nil, os.ErrNotExist, os.ErrPermission, errors.New("private detail")} {
		err := admissionFailure("evidence_unavailable", cause)
		if err.Error() != admissionNeedsActivityText || model.ErrorCodeOf(err) != model.CodeUnavailable || !isAdmissionPreAcceptance(err) {
			t.Fatalf("bad public error: %v", err)
		}
		if cause != nil && !errors.Is(err, cause) {
			t.Fatal("lost diagnostic cause")
		}
	}
	if isAdmissionPreAcceptance(model.NewError(model.CodeUnavailable, "destination retired")) {
		t.Fatal("changed ordinary unavailable classification")
	}
}

func TestAdmissionUnknownAndOwnerChangeNeedFreshExactActivity(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	admissionAvailable(t, f, a, false)
	r := admissionWriteHeld(t, f, a)
	old := captureAdmissionActivity(a, r.Barrier)
	admissionActivate(t, f, a, admissionTestCursor(1))
	admissionAvailable(t, f, a, true)
	moved := a
	moved.Owner = &model.ProcessRef{PID: 2345, Start: "process-two", Role: "client"}
	admissionAvailable(t, f, moved, false)
	if err := clearAdmissionLocked(f, old, moved, admissionTestCursor(2), admissionTestBuild); err == nil {
		t.Fatal("old-owner witness cleared moved registration")
	}
	admissionActivate(t, f, moved, admissionTestCursor(2))
	admissionAvailable(t, f, moved, true)
	a.Generation = newID()
	admissionAvailable(t, f, a, false)
}

func TestAdmissionWitnessPredatingHoldOrKeyRotationCannotClear(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := admissionWriteHeld(t, f, a)
	old := captureAdmissionActivity(a, r.Barrier)
	token := newID()
	if err := applyAdmissionHoldLocked(f, r.Subject, a.Owner, token, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := clearAdmissionLocked(f, old, a, admissionTestCursor(2), admissionTestBuild); err == nil {
		t.Fatal("old barrier cleared")
	}
	r = admissionRead(t, f, a)
	beforeKey := captureAdmissionActivity(a, r.Barrier)
	a.KeyHash = admissionDigest([]byte("rotated"))
	if err := clearAdmissionLocked(f, beforeKey, a, admissionTestCursor(3), admissionTestBuild); err == nil {
		t.Fatal("old credential witness cleared")
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	if admissionRead(t, f, a).Barrier != token {
		t.Fatal("activity changed replay barrier")
	}
}

func admissionPreparePair(t *testing.T, f admissionFiles) (model.Session, model.Session, admissionRecord) {
	t.Helper()
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	r, err := prepareAdmissionArrivalLocked(f, b, []admissionSubject{admissionSubjectOf(a)}, false, admissionTestCursor(1), admissionTestBuild)
	if err != nil {
		t.Fatal(err)
	}
	return a, b, r
}
func admissionComplete(t *testing.T, f admissionFiles, b model.Session, r admissionRecord, verified bool) {
	t.Helper()
	proof := admissionPublicationProof{r.Subject, r.Operation.Proposal, admissionTestCursor(2), admissionTestCursor(3), verified}
	if err := completeAdmissionArrivalLocked(f, b, proof); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionPublicationRequiresPeerHoldsAndPositiveProof(t *testing.T) {
	f := admissionTestFiles(t)
	a, b, r := admissionPreparePair(t, f)
	proof := admissionPublicationProof{r.Subject, r.Operation.Proposal, admissionTestCursor(2), admissionTestCursor(2), true}
	if err := completeAdmissionArrivalLocked(f, b, proof); err == nil {
		t.Fatal("published availability without durable peer holds")
	}
	admissionAvailable(t, f, a, false)
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionComplete(t, f, b, r, true)
	admissionAvailable(t, f, b, true)
	admissionAvailable(t, f, a, false)
}

func TestAdmissionRecoveredGrantCannotOverwriteLaterHold(t *testing.T) {
	for _, laterFirst := range []bool{false, true} {
		t.Run(strconv.FormatBool(laterFirst), func(t *testing.T) {
			runAdmissionLaterHoldCase(t, laterFirst)
		})
	}
}

func TestAdmissionCompletionWithUnverifiedSuffixStaysHeld(t *testing.T) {
	f := admissionTestFiles(t)
	_, b, r := admissionPreparePair(t, f)
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionComplete(t, f, b, r, false)
	admissionAvailable(t, f, b, false)
	if admissionRead(t, f, b).Operation.Phase != "complete" {
		t.Fatal("bookkeeping not completed")
	}
}

func TestAdmissionDuplicateAfterPeerActivityDoesNotRehold(t *testing.T) {
	f := admissionTestFiles(t)
	a, b, r := admissionPreparePair(t, f)
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionComplete(t, f, b, r, true)
	admissionActivate(t, f, a, admissionTestCursor(4))
	before := admissionRead(t, f, a)
	if _, err := prepareAdmissionArrivalLocked(f, b, []admissionSubject{before.Subject}, false, admissionTestCursor(5), admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	after := admissionRead(t, f, a)
	if !after.Available || after.Barrier != before.Barrier || len(after.Applied) != len(before.Applied) {
		t.Fatal("duplicate reheld authenticated peer")
	}
}

func runAdmissionLaterHoldCase(t *testing.T, laterFirst bool) {
	t.Helper()
	f := admissionTestFiles(t)
	_, b, r := admissionPreparePair(t, f)
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	u := newID()
	if laterFirst {
		if err := applyAdmissionHoldLocked(f, r.Subject, b.Owner, u, admissionTestBuild); err != nil {
			t.Fatal(err)
		}
	}
	admissionComplete(t, f, b, r, true)
	if !laterFirst {
		if err := applyAdmissionHoldLocked(f, r.Subject, b.Owner, u, admissionTestBuild); err != nil {
			t.Fatal(err)
		}
	}
	got := admissionRead(t, f, b)
	if got.Barrier != u || got.Operation.Phase != "complete" {
		t.Fatal("later hold or receipt completion lost")
	}
	admissionAvailable(t, f, b, false)
}
