package bus

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestPruneSettlesOnlyPendingMessagesFromRecordedEarlierGenerations(t *testing.T) {
	f := newEmitFixture(t)
	kept := f.queue(t, "waiting for its own closed chat", time.Now())
	earlier := f.queue(t, "waiting for a replaced chat", time.Now())
	f.rewrite(t, earlier.ID, func(msg *model.Message) { msg.TargetGeneration = newID() })
	gone := f.queue(t, "destination no longer recorded", time.Now())
	f.rewrite(t, gone.ID, func(msg *model.Message) { msg.To = "cursor:" + newID() })
	bad := f.queue(t, "unknown generation", time.Now())
	f.rewrite(t, bad.ID, func(msg *model.Message) { msg.TargetGeneration = "" })
	if err := f.store.Update(f.target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PruneRetired(true, nil, 0); err != nil {
		t.Fatal(err)
	}
	assertMessagesStillWait(t, f, kept, earlier, gone, bad)
	if _, err := f.store.PruneRetired(false, nil, 0); err != nil {
		t.Fatal(err)
	}
	assertMessagesStillWait(t, f, kept, gone, bad)
	got := f.read(t, earlier.ID)
	if got.Status != model.StatusUnknownTimeout || got.Receipt == nil || got.Receipt.Error != model.RestartedChatNote {
		t.Fatalf("prune lost the evidence for an earlier generation: %+v", got)
	}
}

func TestPruneRetryKeepsReplacementEvidenceUntilSettlement(t *testing.T) {
	t.Run("settlement fails", func(t *testing.T) {
		checkPruneRetryAfterWriteFailure(t, "commits", model.StatusPendingActivity)
	})
	t.Run("deletion fails", func(t *testing.T) {
		checkPruneRetryAfterWriteFailure(t, "sessions", model.StatusUnknownTimeout)
	})
}

func checkPruneRetryAfterWriteFailure(t *testing.T, directory string, wantAfterFailure model.DeliveryStatus) {
	t.Helper()
	f := newEmitFixture(t)
	msg := f.queue(t, "waiting for an earlier generation", time.Now())
	f.rewrite(t, msg.ID, func(m *model.Message) { m.TargetGeneration = newID() })
	if err := f.store.Update(f.target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.store.dir, directory)
	if err := os.Chmod(path, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0700) })
	if _, err := f.store.PruneRetired(false, nil, 0); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("prune on read-only %s: %v", directory, err)
	}
	saved, err := f.store.session(f.target.ID)
	if err != nil || !saved.Retired || saved.Generation != f.target.Generation {
		t.Fatalf("failed prune lost the retired replacement record: %v", err)
	}
	if got := f.read(t, msg.ID); got.Status != wantAfterFailure {
		t.Fatalf("after failed prune the outcome is %s, want %s", got.Status, wantAfterFailure)
	}
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	assertPruneRetrySettledAndDeleted(t, f, msg.ID)
}

func assertPruneRetrySettledAndDeleted(t *testing.T, f emitFixture, id string) {
	t.Helper()
	if _, err := f.store.PruneRetired(false, nil, 0); err != nil {
		t.Fatal(err)
	}
	got := f.read(t, id)
	if got.Status != model.StatusUnknownTimeout || got.Receipt == nil || got.Receipt.Error != model.RestartedChatNote {
		t.Fatalf("retry did not settle the earlier generation: %+v", got)
	}
	if _, err := f.store.session(f.target.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry did not delete the retired replacement record: %v", err)
	}
}

func assertMessagesStillWait(t *testing.T, f emitFixture, messages ...model.Message) {
	t.Helper()
	for _, msg := range messages {
		if got := f.read(t, msg.ID); got.Status != model.StatusPendingActivity {
			t.Fatalf("prune settled a message without a confirmed replacement: %+v", got)
		}
	}
}

func TestDoctorCountsOnlyEligibleWaitingMessagesWithoutRepairingMarkers(t *testing.T) {
	f := newEmitFixture(t)
	closed := f.queue(t, "same generation", time.Now())
	earlier := f.queue(t, "previous generation", time.Now())
	f.rewrite(t, earlier.ID, func(msg *model.Message) { msg.TargetGeneration = newID() })
	gone := f.queue(t, "missing chat", time.Now())
	f.rewrite(t, gone.ID, func(msg *model.Message) { msg.To = "cursor:" + newID() })
	bad := f.queue(t, "no generation", time.Now())
	f.rewrite(t, bad.ID, func(msg *model.Message) { msg.TargetGeneration = "" })
	stale := newID()
	if err := markers(f.store).add(stale, true); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Update(f.target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	report, err := f.store.Diagnostics(t.Context())
	if err != nil || report.WaitingMessages.Earlier != 1 || report.WaitingMessages.Closed != 1 {
		t.Fatalf("unexpected diagnostics: %+v, %v", report.WaitingMessages, err)
	}
	assertMessagesStillWait(t, f, closed, earlier, gone, bad)
	if _, err := os.Stat(markers(f.store).path(stale)); err != nil {
		t.Fatalf("doctor changed the missing-message marker: %v", err)
	}
}
