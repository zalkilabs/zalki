package bus

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func admissionOrphanPointer(t *testing.T, f admissionFiles, v model.Session, kind string) admissionPending {
	t.Helper()
	p := admissionPending{Schema: admissionSchema, Subject: admissionSubjectOf(v), Token: newID(), Kind: kind}
	r, err := f.read(p.Subject)
	switch {
	case errors.Is(err, os.ErrNotExist):
		p.Absent = true
	case err != nil:
		t.Fatal(err)
	default:
		p.PreviousBarrier = r.Barrier
		if r.Operation != nil {
			p.PreviousOperation = r.Operation.Token
		}
	}
	if err := f.writePending(p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAdmissionPointerDurableBeforePreparation(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(strconv.FormatBool(after), func(t *testing.T) { runAdmissionPointerBeforePreparation(t, after) })
	}
}
func runAdmissionPointerBeforePreparation(t *testing.T, after bool) {
	t.Helper()
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	broken := f
	broken.replace = func(path string, data []byte) error {
		if strings.HasSuffix(path, ".pending") {
			if after {
				if err := fsutil.WriteAtomic(path, data); err != nil {
					return err
				}
			}
			return os.ErrPermission
		}
		t.Fatal("canonical preparation crossed failed pointer durability")
		return nil
	}
	if _, err := prepareAdmissionArrivalLocked(broken, b, []admissionSubject{admissionSubjectOf(a)}, false, admissionTestCursor(1), admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if _, err := f.read(admissionSubjectOf(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("canonical publication before pointer durability")
	}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if after {
		admissionAvailable(t, f, a, false)
		admissionActivate(t, f, a, admissionTestCursor(2))
	}
	admissionAvailable(t, f, a, true)
}

func admissionPriorPublication(t *testing.T, f admissionFiles, b model.Session) admissionRecord {
	t.Helper()
	r, err := prepareAdmissionArrivalLocked(f, b, nil, false, admissionTestCursor(1), admissionTestBuild)
	if err != nil {
		t.Fatal(err)
	}
	proof := admissionPublicationProof{r.Subject, r.Operation.Proposal, admissionTestCursor(2), admissionTestCursor(2), true}
	if err := completeAdmissionArrivalLocked(f, b, proof); err != nil {
		t.Fatal(err)
	}
	return admissionRead(t, f, b)
}

func TestAdmissionOrphanBesidePriorTerminalFinishesWithoutB(t *testing.T) {
	for _, kind := range []string{"arrival", "owner-attachment", "uncertainty"} {
		t.Run(kind, func(t *testing.T) { runAdmissionPriorTerminalOrphan(t, kind) })
	}
}
func runAdmissionPriorTerminalOrphan(t *testing.T, kind string) {
	t.Helper()
	f := admissionTestFiles(t)
	a, c, b := admissionTestSession(), admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	admissionWriteHeld(t, f, c)
	admissionActivate(t, f, c, admissionTestCursor(1))
	prior := admissionPriorPublication(t, f, b)
	oldA := captureAdmissionActivity(a, admissionRead(t, f, a).Barrier)
	p := admissionOrphanPointer(t, f, b, kind)
	// The observed proposed owner was lost before preparation. B never returns.
	b.Owner = &model.ProcessRef{PID: 9999, Start: "lost-proposed-owner", Role: "client"}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a, c}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	got := admissionRead(t, f, b)
	if got.Publication == nil || *got.Publication != *prior.Publication || got.Operation.Token != p.Token || got.Operation.Phase != "abandoned-unpublished" || !got.Missing || got.Available {
		t.Fatal("prior publication or terminal missing observation lost")
	}
	if err := clearAdmissionLocked(f, oldA, a, admissionTestCursor(3), admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal("pre-T witness cleared new protection")
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	admissionAvailable(t, f, a, true)
	admissionAvailable(t, f, c, false)
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a, c}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionAvailable(t, f, a, true)
}

func TestAdmissionOrphanRecoveryEveryAtomicWriteCut(t *testing.T) {
	for _, after := range []bool{false, true} {
		for failAt := 1; failAt <= 5; failAt++ {
			t.Run(strconv.FormatBool(after)+"/"+strconv.Itoa(failAt), func(t *testing.T) { runAdmissionOrphanWriteCut(t, after, failAt) })
		}
	}
}
func runAdmissionOrphanWriteCut(t *testing.T, after bool, failAt int) {
	t.Helper()
	f := admissionTestFiles(t)
	a, c, b := admissionTestSession(), admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionWriteHeld(t, f, c)
	prior := admissionPriorPublication(t, f, b)
	p := admissionOrphanPointer(t, f, b, "owner-attachment")
	broken, writes := f, 0
	broken.replace = func(path string, data []byte) error {
		writes++
		if writes == failAt && !after {
			return os.ErrPermission
		}
		if err := fsutil.WriteAtomic(path, data); err != nil {
			return err
		}
		if writes == failAt {
			return os.ErrPermission
		}
		return nil
	}
	rows := []model.Session{a, c}
	if err := recoverAdmissionOrphansLocked(broken, rows, true, admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("cut not reached: writes=%d err=%v", writes, err)
	}
	// Fresh files instance: no reliance on memory of the failed attempt.
	restarted := admissionFilesFor(StoreAt(f.root))
	if err := recoverAdmissionOrphansLocked(restarted, rows, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	got := admissionRead(t, f, b)
	if got.Publication == nil || *got.Publication != *prior.Publication || !admissionHasReceipt(got, p.Token) {
		t.Fatal("publication/protection evidence lost")
	}
	admissionActivate(t, restarted, a, admissionTestCursor(3))
	admissionAvailable(t, restarted, a, true)
	admissionAvailable(t, restarted, c, false)
}

func TestAdmissionTerminalCleanupPreservesLaterHold(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionPriorPublication(t, f, b)
	p := admissionOrphanPointer(t, f, b, "uncertainty")
	broken := f
	broken.remove = func(string) error { return os.ErrPermission }
	if err := recoverAdmissionOrphansLocked(broken, []model.Session{a}, true, admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	later := newID()
	if err := applyAdmissionHoldLocked(f, admissionSubjectOf(b), b.Owner, later, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	got := admissionRead(t, f, b)
	if got.Barrier != later || got.Available || !admissionHasReceipt(got, p.Token) {
		t.Fatal("terminal cleanup replaced later barrier")
	}
}

func TestAdmissionPendingCorruptionIsLocalToGrokAdmission(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	p := admissionOrphanPointer(t, f, b, "arrival")
	dir, err := f.pendingDirectory(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, p.Token+".pending"), []byte(`{"schema":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkAdmissionLocked(f, a, admissionTestBuild, currentAdmissionEvidence{true}); !isAdmissionPreAcceptance(err) {
		t.Fatal("corrupt pointer released Grok target")
	}
	nonGrok := a
	nonGrok.Kind = "codex"
	if err := checkAdmissionLocked(f, nonGrok, admissionTestBuild, currentAdmissionEvidence{}); err != nil {
		t.Fatal("unrelated target paid for Grok pointer")
	}
	before, _ := os.ReadFile(filepath.Join(dir, p.Token+".pending"))
	if _, err := StoreAt(f.root).List(); err != nil {
		t.Fatal("old journal reader parsed nested pointer", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, p.Token+".pending"))
	if !bytes.Equal(before, after) {
		t.Fatal("ordinary core reader changed nested pointer")
	}
}

func TestAdmissionKnownMissingIndexNeverReleasesHold(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	r, err := prepareAdmissionArrivalLocked(f, b, []admissionSubject{admissionSubjectOf(a)}, false, admissionTestCursor(1), admissionTestBuild)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := f.pendingDirectory(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, r.Operation.Token+".pending")); err != nil {
		t.Fatal(err)
	}
	records, err := f.records()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyAdmissionPendingCoverage(f, records); !isAdmissionPreAcceptance(err) {
		t.Fatal("known active receipt lost its pointer silently")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := f.write(admissionRead(t, f, a)); err == nil {
		t.Fatal("ordinary write recreated missing index as empty evidence")
	}
}

func TestAdmissionTerminalSyncFailureCannotRemoveGuard(t *testing.T) {
	for _, visibleUnlink := range []bool{false, true} {
		t.Run(strconv.FormatBool(visibleUnlink), func(t *testing.T) { runAdmissionTerminalSyncCut(t, visibleUnlink) })
	}
}
func runAdmissionTerminalSyncCut(t *testing.T, visibleUnlink bool) {
	t.Helper()
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionPriorPublication(t, f, b)
	p := admissionOrphanPointer(t, f, b, "owner-attachment")
	dir, err := f.pendingDirectory(false)
	if err != nil {
		t.Fatal(err)
	}
	broken := f
	broken.remove = func(path string) error {
		if visibleUnlink {
			return os.Remove(path)
		}
		return nil // Model unlink not durable at the failed directory sync.
	}
	broken.syncDir = func(path string) error {
		if path == dir {
			return os.ErrPermission
		}
		return fsutil.SyncDir(path)
	}
	if err := recoverAdmissionOrphansLocked(broken, []model.Session{a}, true, admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if got := admissionRead(t, f, b); got.Operation.Token != p.Token || admissionOperationActive(got.Operation) || got.Available {
		t.Fatal("guard removed before durable terminal protection")
	}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	admissionActivate(t, f, a, admissionTestCursor(3))
	admissionAvailable(t, f, a, true)
}

func TestAdmissionPendingGuardRequiresCanonicalTerminalDurability(t *testing.T) {
	f := admissionTestFiles(t)
	a, b := admissionTestSession(), admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionPriorPublication(t, f, b)
	p := admissionOrphanPointer(t, f, b, "uncertainty")
	canonical, err := f.directory(false)
	if err != nil {
		t.Fatal(err)
	}
	broken := f
	broken.syncDir = func(path string) error {
		if path == canonical {
			return os.ErrPermission
		}
		return fsutil.SyncDir(path)
	}
	broken.remove = func(string) error { t.Fatal("unlink preceded terminal directory durability"); return nil }
	if err := recoverAdmissionOrphansLocked(broken, []model.Session{a}, true, admissionTestBuild); !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if _, err := f.readPending(p.Token); err != nil {
		t.Fatal("terminal sync failure discarded guard", err)
	}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a}, true, admissionTestBuild); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionPendingSymlinkAndMismatchedPreimageFailClosed(t *testing.T) {
	f := admissionTestFiles(t)
	b := admissionTestSession()
	admissionPriorPublication(t, f, b)
	p := admissionOrphanPointer(t, f, b, "owner-attachment")
	later := newID()
	// An unexplained different canonical preimage cannot be discarded as old U.
	r := admissionRead(t, f, b)
	r.Barrier = later
	if err := f.write(r); err != nil {
		t.Fatal(err)
	}
	if err := recoverAdmissionOrphansLocked(f, nil, true, admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal("unrelated preimage overwritten")
	}
	dir, err := f.pendingDirectory(false)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, p.Token+".pending")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "pointer")
	if err := os.WriteFile(outside, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pending(); err == nil {
		t.Fatal("symlink pointer read")
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "unchanged" {
		t.Fatal("symlink target modified")
	}
}

func TestAdmissionOrphanIncompleteScanCannotRetireGuard(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	admissionWriteHeld(t, f, a)
	before, err := f.readNamed(admissionSubjectOf(a).filename())
	if err != nil {
		t.Fatal(err)
	}
	if err := recoverAdmissionOrphansLocked(f, []model.Session{a}, false, admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal("incomplete orphan scope accepted", err)
	}
	after, err := f.readNamed(admissionSubjectOf(a).filename())
	if err != nil || string(before) != string(after) {
		t.Fatal("incomplete observation changed a peer", err)
	}
}
