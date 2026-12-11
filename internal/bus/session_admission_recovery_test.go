package bus

import (
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func admissionUnresolvedFixture(t *testing.T, f admissionFiles) (model.Session, model.Session, model.Session, admissionRecord) {
	t.Helper()
	a, c, b := admissionTestSession(), admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	admissionWriteHeld(t, f, c)
	admissionActivate(t, f, c, admissionTestCursor(1))
	b.Owner = nil
	r, err := prepareAdmissionArrivalLocked(f, b, nil, true, admissionTestCursor(1), admissionTestBuild)
	if err != nil {
		t.Fatal(err)
	}
	return a, c, b, r
}
func admissionRecoveryView(a, c, b model.Session) admissionUnpublishedRecovery {
	return admissionUnpublishedRecovery{admissionSubjectOf(b), true, true, []admissionSubject{admissionSubjectOf(a), admissionSubjectOf(c)}}
}

func TestAdmissionUnpublishedGuardFinishesWithoutB(t *testing.T) {
	f := admissionTestFiles(t)
	a, c, b, r := admissionUnresolvedFixture(t, f)
	admissionAvailable(t, f, a, false)
	admissionAvailable(t, f, c, false)
	view := admissionRecoveryView(a, c, b)
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if got := admissionRead(t, f, b); got.Operation.Phase != "abandoned-unpublished" || got.Available {
		t.Fatal("failed attempt not terminal-held")
	}
	records, err := f.records()
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planAdmissionTopology(records, []model.Session{a, c}, true)
	if err != nil || len(plan.changes) != 0 {
		t.Fatal("terminal failed attempt recreated missing-peer uncertainty")
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	admissionAvailable(t, f, a, true)
	admissionAvailable(t, f, c, false)
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := protectAdmissionPeersLocked(f, r.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionAvailable(t, f, a, true)
}

func TestAdmissionUnpublishedRecoveryAcrossEveryWriteFailure(t *testing.T) {
	for _, afterWrite := range []bool{false, true} {
		for failAt := 1; failAt <= 4; failAt++ {
			t.Run(strconv.FormatBool(afterWrite)+"/"+strconv.Itoa(failAt), func(t *testing.T) {
				runAdmissionUnpublishedFault(t, afterWrite, failAt)
			})
		}
	}
}

func TestAdmissionIncompleteScopeCannotRetireGuard(t *testing.T) {
	f := admissionTestFiles(t)
	a, c, b, _ := admissionUnresolvedFixture(t, f)
	view := admissionRecoveryView(a, c, b)
	view.completeScope = false
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal("incomplete scope accepted")
	}
	view.completeScope = true
	view.publicationAbsent = false
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal("committed status guessed")
	}
	if admissionRead(t, f, b).Operation.Phase != "unresolved" {
		t.Fatal("guard changed before proof")
	}
	admissionAvailable(t, f, a, false)
}

func TestAdmissionLaterGenerationCannotReviveAbandonedGuard(t *testing.T) {
	f := admissionTestFiles(t)
	a, c, b, old := admissionUnresolvedFixture(t, f)
	view := admissionRecoveryView(a, c, b)
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	b.Generation = newID()
	b.Owner = a.Owner
	fresh, err := prepareAdmissionArrivalLocked(f, b, []admissionSubject{admissionSubjectOf(a)}, false, admissionTestCursor(3), admissionTestBuild)
	if err != nil {
		t.Fatal(err)
	}
	if err := protectAdmissionPeersLocked(f, fresh.Subject, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := resolveUnpublishedAdmissionLocked(f, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if got := admissionRead(t, f, a); got.Barrier != fresh.Operation.Token || got.Available {
		t.Fatal("old guard altered new hold")
	}
	if got, err := f.read(old.Subject); err != nil || got.Operation.Phase != "abandoned-unpublished" {
		t.Fatal("old guard revived")
	}
}

func runAdmissionUnpublishedFault(t *testing.T, afterWrite bool, failAt int) {
	t.Helper()
	f := admissionTestFiles(t)
	a, c, b, _ := admissionUnresolvedFixture(t, f)
	calls := 0
	broken := f
	broken.replace = func(path string, data []byte) error {
		calls++
		if calls == failAt && !afterWrite {
			return os.ErrPermission
		}
		if err := fsutil.WriteAtomic(path, data); err != nil {
			return err
		}
		if calls == failAt {
			return os.ErrPermission
		}
		return nil
	}
	view := admissionRecoveryView(a, c, b)
	if err := resolveUnpublishedAdmissionLocked(broken, view, admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("fault not observed at %d: %v", failAt, err)
	}
	// New instance represents restart; B never publishes or returns.
	restarted := admissionFiles{root: f.root, replace: fsutil.WriteAtomic}
	if err := resolveUnpublishedAdmissionLocked(restarted, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionActivate(t, restarted, a, admissionTestCursor(4))
	if err := resolveUnpublishedAdmissionLocked(restarted, view, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionAvailable(t, restarted, a, true)
	admissionAvailable(t, restarted, c, false)
}
