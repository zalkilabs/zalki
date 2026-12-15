package bus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// An access rule can stop the list of a folder whose mode is right. The folder
// is still named, so a hidden list never reads as "no problem".
func TestDiagnosticsNamesASessionsFolderThatARuleStopsFromBeingListed(t *testing.T) {
	store := fixtureStore(t)
	register(t, store, "cursor")
	denyFolderListing(t, filepath.Join(store.dir, sessionsDir))
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !report.SessionsUnreadable || !slices.Equal(report.UnusableFolders, []string{sessionsDir}) {
		t.Fatalf("unreadable %v, folders %v", report.SessionsUnreadable, report.UnusableFolders)
	}
}

func TestDiagnosticsNamesARuntimesFolderThatARuleStopsFromBeingListed(t *testing.T) {
	store := fixtureStore(t)
	session, _ := register(t, store, "cursor")
	runtimes := filepath.Join(store.dir, "runtimes")
	if err := os.MkdirAll(runtimes, 0o700); err != nil {
		t.Fatal(err)
	}
	denyFolderListing(t, runtimes)

	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.UnusableFolders, []string{"runtimes"}) || len(report.Runtimes) != 0 || len(report.UntrackedProcesses) != 0 {
		t.Fatalf("folders %v, runtimes %v, untracked %v", report.UnusableFolders, report.Runtimes, report.UntrackedProcesses)
	}
	if report.SessionsUnreadable || !report.SessionScanComplete || len(report.Sessions) != 1 || report.Sessions[0].ID != session.ID {
		t.Fatalf("sessions unreadable %v, complete %v, sessions %v", report.SessionsUnreadable, report.SessionScanComplete, report.Sessions)
	}
}

func denyFolderListing(t *testing.T, folder string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("an access rule does not stop root")
	}
	if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny list", folder).CombinedOutput(); err != nil {
		t.Skipf("this volume takes no access rule: %v %s", err, out)
	}
	// The test context ends before the cleanups run.
	cleanup := context.WithoutCancel(t.Context())
	t.Cleanup(func() { _ = exec.CommandContext(cleanup, "/bin/chmod", "-N", folder).Run() })
	if _, err := os.ReadDir(folder); err == nil {
		t.Skip("the access rule does not stop the list")
	}
}
