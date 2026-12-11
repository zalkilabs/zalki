package bus

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func admissionTestEvent(seq uint64, grokRegistration bool) eventRecord {
	cursor := admissionTestCursor(seq)
	kind, eventType := "codex", model.EventSessionStateChanged
	prior := model.StateReady
	if grokRegistration {
		kind = "grok"
		eventType = model.EventSessionRegistered
		prior = ""
	}
	return eventRecord{Epoch: cursor.Epoch, Sequence: seq, Event: model.Event{ID: cursor.EventID, TransactionID: model.DeriveUUID("admission-test-tx", strconv.FormatUint(seq, 10)), Type: eventType, OccurredAt: "2026-12-10T00:00:00Z", Session: model.EventSession{ID: kind + ":00000000-0000-4000-8000-000000000002", Generation: "00000000-0000-4000-8000-000000000003", Previous: prior, State: model.StateBusy}}}
}
func admissionTestMeta(first, last uint64) eventMetadata {
	count := last - first + 1
	return eventMetadata{Epoch: admissionTestCursor(1).Epoch, First: first, Last: last, Count: count, Bytes: count * 400}
}
func admissionWriteFloor(t *testing.T, f admissionFiles, c admissionCoverage) {
	t.Helper()
	result := writeAdmissionCoverageLocked(f, admissionCoverage{}, c)
	if result.err != nil || !result.verified {
		t.Fatalf("floor write: %v", result.err)
	}
}

func TestAdmissionCoverageUnrelatedTrafficPreservesIdleChat(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	before, err := f.readNamed(admissionSubjectOf(a).filename())
	if err != nil {
		t.Fatal(err)
	}
	floor := admissionCoverage{admissionSchema, admissionTestCursor(1)}
	admissionWriteFloor(t, f, floor)
	for batch := 0; batch < 4; batch++ {
		var events []eventRecord
		for offset := uint64(1); offset <= 4096; offset++ {
			events = append(events, admissionTestEvent(floor.Through.Sequence+offset, false))
		}
		result := advanceAdmissionCoverageLocked(f, floor, events, func(eventRecord) error { t.Fatal("unrelated event changed admission"); return nil })
		if result.err != nil || !result.verified {
			t.Fatalf("coverage advance: %v", result.err)
		}
		floor = result.visible
		meta := admissionTestMeta(floor.Through.Sequence-4095, floor.Through.Sequence)
		start, end, err := admissionUncoveredRange(admissionTestCursor(1), floor, meta)
		if err != nil || start != 0 || end != 0 {
			t.Fatalf("idle checkpoint aged out: %d..%d %v", start, end, err)
		}
		admissionAvailable(t, f, a, true)
	}
	after, err := f.readNamed(admissionSubjectOf(a).filename())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("unrelated traffic rewrote idle subject")
	}
}

func TestAdmissionCoverageHoldsBeforeFloorAndReopensSyncError(t *testing.T) {
	for _, newVisible := range []bool{false, true} {
		t.Run(strconv.FormatBool(newVisible), func(t *testing.T) {
			runAdmissionCoverageSyncFault(t, newVisible)
		})
	}
}

func TestAdmissionCoverageFailedEffectNeverAdvances(t *testing.T) {
	f := admissionTestFiles(t)
	prior := admissionCoverage{admissionSchema, admissionTestCursor(1)}
	admissionWriteFloor(t, f, prior)
	result := advanceAdmissionCoverageLocked(f, prior, []eventRecord{admissionTestEvent(2, true)}, func(eventRecord) error { return os.ErrPermission })
	if result.verified || !errors.Is(result.err, os.ErrPermission) {
		t.Fatal("failed effect claimed coverage")
	}
	got, err := f.readCoverage()
	if err != nil || got != prior {
		t.Fatal("floor changed before failed effect")
	}
}

func TestAdmissionCoverageFirstMinusOneBoundary(t *testing.T) {
	meta := admissionTestMeta(100, 199)
	for _, seq := range []uint64{98, 99, 100, 199, 200} {
		floor := admissionCoverage{admissionSchema, admissionTestCursor(seq)}
		want := seq >= 99 && seq <= 199
		if floor.coversRemovedPrefix(meta) != want {
			t.Fatalf("wrong prefix at %d", seq)
		}
		_, _, err := admissionUncoveredRange(admissionTestCursor(1), floor, meta)
		if (err == nil) != want {
			t.Fatalf("wrong range at %d: %v", seq, err)
		}
	}
}

func TestAdmissionCoverageRejectsGapsEpochsAndUnknownSchema(t *testing.T) {
	f := admissionTestFiles(t)
	prior := admissionCoverage{admissionSchema, admissionTestCursor(1)}
	admissionWriteFloor(t, f, prior)
	gap := advanceAdmissionCoverageLocked(f, prior, []eventRecord{admissionTestEvent(3, false)}, nil)
	if gap.err == nil {
		t.Fatal("sequence gap accepted")
	}
	changed := admissionTestEvent(2, false)
	changed.Epoch = newID()
	if result := advanceAdmissionCoverageLocked(f, prior, []eventRecord{changed}, nil); result.err == nil {
		t.Fatal("epoch change accepted")
	}
	if err := f.writeNamed("coverage.json", admissionCoverage{99, prior.Through}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.readCoverage(); err == nil {
		t.Fatal("future schema accepted")
	}
}

func runAdmissionCoverageSyncFault(t *testing.T, newVisible bool) {
	t.Helper()
	f := admissionTestFiles(t)
	a := admissionTestSession()
	admissionWriteHeld(t, f, a)
	admissionActivate(t, f, a, admissionTestCursor(1))
	prior := admissionCoverage{admissionSchema, admissionTestCursor(1)}
	admissionWriteFloor(t, f, prior)
	broken := f
	broken.replace = func(path string, b []byte) error {
		if filepath.Base(path) != "coverage.json" {
			return fsutil.WriteAtomic(path, b)
		}
		if admissionRead(t, f, a).Available {
			t.Fatal("floor precedes durable hold")
		}
		if newVisible {
			if err := fsutil.WriteAtomic(path, b); err != nil {
				return err
			}
		}
		return os.ErrPermission
	}
	event := admissionTestEvent(2, true)
	result := advanceAdmissionCoverageLocked(broken, prior, []eventRecord{event}, func(e eventRecord) error {
		return applyAdmissionHoldLocked(f, admissionSubjectOf(a), a.Owner, e.Event.ID, admissionTestBuild)
	})
	if !errors.Is(result.err, os.ErrPermission) || !result.verified {
		t.Fatalf("sync failure not revalidated: %+v", result)
	}
	want := uint64(1)
	if newVisible {
		want = 2
	}
	if result.visible.Through.Sequence != want {
		t.Fatal("assumed wrong rename outcome")
	}
	admissionAvailable(t, f, a, false)
}
