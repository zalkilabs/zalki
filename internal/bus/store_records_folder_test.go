package bus

import (
	"os"
	"path/filepath"
	"testing"
)

// A sessions folder that cannot be read is an error, not a list with no sessions.
func TestScanSessionsFailsOnAnUnreadableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	store := fixtureStore(t)
	register(t, store, "codex")
	dir := filepath.Join(store.dir, "sessions")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	items, issues, err := store.scanSessions()
	if err == nil || len(items) != 0 || len(issues) != 0 {
		t.Fatalf("items %d, issues %d, err %v", len(items), len(issues), err)
	}
}

// A state folder with no sessions folder yet is an empty list, as for a new state.
func TestScanSessionsMissingFolderIsAnEmptyList(t *testing.T) {
	store := fixtureStore(t)
	if err := os.RemoveAll(filepath.Join(store.dir, "sessions")); err != nil {
		t.Fatal(err)
	}
	items, issues, err := store.scanSessions()
	if err != nil || len(items) != 0 || len(issues) != 0 {
		t.Fatalf("items %d, issues %d, err %v", len(items), len(issues), err)
	}
}

// Only *.json entries are sessions, in name order, as before.
func TestSessionFilesListsJSONEntriesInNameOrder(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"b.json", "a.json", "c.txt", "d.json.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := sessionFiles(dir)
	want := []string{filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")}
	if err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("%v %v", got, err)
	}
}
