package bus

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A folder that the journal lock does not need leaves the doctor's read under
// the lock, so it never reads while another writer holds it.
func TestDiagnosticsKeepsTheJournalLockWhenAnOddFolderDoesNotRefuseIt(t *testing.T) {
	store := fixtureStore(t)
	register(t, store, "cursor")
	logs := filepath.Join(store.dir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	writer := make(chan error, 1)
	go func() { writer <- store.locked(func() error { close(held); <-release; return nil }) }()
	<-held
	asked := make(chan struct{}, 1)
	previous := storeLockOpened
	storeLockOpened = func() { asked <- struct{}{} }
	t.Cleanup(func() { storeLockOpened = previous })
	read := make(chan error, 1)
	go func() { _, err := store.Diagnostics(t.Context()); read <- err }()
	select {
	case <-asked: // the doctor is at the lock
	case err := <-read:
		t.Fatalf("read while another writer held the journal lock: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the doctor never came to the lock")
	}
	select {
	case err := <-read:
		t.Fatalf("read while another writer held the journal lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-writer; err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
}
