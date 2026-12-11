package bus

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestPruneKeepsRetiredRecordsOnIncompleteMessageScan(t *testing.T) {
	for _, mode := range []string{"listing fails", "read fails"} {
		t.Run(mode, func(t *testing.T) {
			f, msg, other := pruneScanFixture(t)
			dir := filepath.Join(f.store.dir, "messages")
			path, blocked, original := dir, os.FileMode(0300), os.FileMode(0700)
			if mode == "read fails" {
				path, blocked, original = filepath.Join(dir, msg.ID+".json"), 0000, 0600
			}
			if err := os.Chmod(path, blocked); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(path, original) })
			assertPruneRetainsRecords(t, f.store, os.ErrPermission, f.target.ID, other)
			if _, err := os.Stat(markers(f.store).path(msg.ID)); err != nil {
				t.Fatalf("the incomplete scan removed a pending marker: %v", err)
			}
			if err := os.Chmod(path, original); err != nil {
				t.Fatal(err)
			}
			assertPruneRetrySettledAndDeleted(t, f, msg.ID)
			assertPruneDeletedRecord(t, f.store, other)
		})
	}
}

func TestPruneRetainsRecordsWhenAListedMessageDisappears(t *testing.T) {
	f, msg, other := pruneScanFixture(t)
	path := filepath.Join(f.store.dir, "messages", msg.ID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	removed := false
	syncOpenMarkers = func(dir string) error {
		if dir == markers(f.store).dir() && !removed {
			if err := os.Remove(path); err != nil {
				return err
			}
			removed = true
		}
		return fsutil.SyncDir(dir)
	}
	t.Cleanup(func() { syncOpenMarkers = fsutil.SyncDir })
	assertPruneRetainsRecords(t, f.store, os.ErrNotExist, f.target.ID, other)
	if !removed {
		t.Fatal("the test did not remove the listed message")
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	assertPruneRetrySettledAndDeleted(t, f, msg.ID)
	assertPruneDeletedRecord(t, f.store, other)
}

func pruneScanFixture(t *testing.T) (emitFixture, model.Message, string) {
	t.Helper()
	f := newEmitFixture(t)
	msg := f.queue(t, "queued for an earlier generation", time.Now())
	f.rewrite(t, msg.ID, func(current *model.Message) { current.TargetGeneration = newID() })
	other, _ := register(t, f.store, "cursor")
	for _, id := range []string{f.target.ID, other.ID} {
		if err := f.store.Update(id, model.StateRetired, true); err != nil {
			t.Fatal(err)
		}
	}
	return f, msg, other.ID
}

func assertPruneRetainsRecords(t *testing.T, store Store, want error, ids ...string) {
	t.Helper()
	report, err := store.PruneRetired(false, nil, 0)
	if !errors.Is(err, want) || len(report.DeletedSessions) != 0 {
		t.Fatalf("incomplete prune returned %v and deleted %v", err, report.DeletedSessions)
	}
	for _, id := range ids {
		if _, err := store.session(id); err != nil {
			t.Fatalf("incomplete prune lost %s: %v", id, err)
		}
	}
}

func TestPruneRetainsOtherRecordsWhenAnAttemptTargetCannotBeRead(t *testing.T) {
	f, earlier, other := pruneScanFixture(t)
	f.store = f.store.With(WithUnconfirmedAfter(DefaultUnconfirmedAfter))
	attempts := unconfirmedFixture{emitFixture: f}
	msg := attempts.attempt(t, time.Hour, f.target.Generation)
	path := attempts.sessionPath(t)
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	assertPruneRetainsRecords(t, f.store, os.ErrPermission, other)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	assertPruneRetrySettledAndDeleted(t, f, earlier.ID)
	assertPruneDeletedRecord(t, f.store, other)
	attempts.wantUnknown(t, msg.ID, true)
}

func TestUnconfirmedSettlementReportsAMissingSecondRead(t *testing.T) {
	f := newUnconfirmedFixture(t)
	msg := f.attempt(t, time.Hour, f.target.Generation)
	path := filepath.Join(f.store.dir, "messages", msg.ID+".json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := settleUnconfirmed(f.store, msg, time.Now()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the listed message disappeared before settlement: %v", err)
	}
}

func TestPruneRetainsRecordsUntilVisibleSettlementIsDurable(t *testing.T) {
	f, msg, other := pruneScanFixture(t)
	if err := settleEarlierMessage(f.store, msg); err != nil {
		t.Fatal(err)
	}
	syncErr := errors.New("messages directory sync failed")
	messages := filepath.Join(f.store.dir, "messages")
	syncOpenMarkers = func(dir string) error {
		if dir == messages {
			return syncErr
		}
		return fsutil.SyncDir(dir)
	}
	t.Cleanup(func() { syncOpenMarkers = fsutil.SyncDir })
	assertPruneRetainsRecords(t, f.store, syncErr, f.target.ID, other)

	syncOpenMarkers = fsutil.SyncDir
	assertPruneRetrySettledAndDeleted(t, f, msg.ID)
	assertPruneDeletedRecord(t, f.store, other)
}

func assertPruneDeletedRecord(t *testing.T, store Store, id string) {
	t.Helper()
	if _, err := store.session(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry kept retired record %s: %v", id, err)
	}
}
