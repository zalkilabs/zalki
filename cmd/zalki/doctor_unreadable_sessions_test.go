package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The doctor still gives its report, with the path named, when the "sessions"
// path cannot be used. It changes nothing there.
func TestDoctorReportsAnUnusableSessionsPathAndRunsTheOtherChecks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	for name, spoil := range map[string]func(t *testing.T, sessions string){
		"closed folder": func(t *testing.T, sessions string) {
			t.Helper()
			mustChmod(t, sessions, 0)
		},
		"open to others": func(t *testing.T, sessions string) {
			t.Helper()
			mustChmod(t, sessions, 0o755)
		},
		"plain file": func(t *testing.T, sessions string) {
			t.Helper()
			replaceSessions(t, sessions, "")
		},
		"link to a folder": func(t *testing.T, sessions string) {
			t.Helper()
			replaceSessions(t, sessions, t.TempDir())
		},
		"link to nothing": func(t *testing.T, sessions string) {
			t.Helper()
			replaceSessions(t, sessions, sessions+"-gone")
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := configTestHome(t)
			state := filepath.Join(t.TempDir(), "state")
			sessions := filepath.Join(state, "sessions")
			if err := os.MkdirAll(sessions, 0o700); err != nil {
				t.Fatal(err)
			}
			spoil(t, sessions)
			t.Cleanup(func() { _ = os.Chmod(sessions, 0o700) })
			before, err := os.Lstat(sessions)
			if err != nil {
				t.Fatal(err)
			}
			checkDoctorNamesFolder(t, home, state, "sessions")
			if out, _, _ := execute(t, home, "", "--state", state, "doctor"); strings.Contains(out, "No sessions") || strings.Contains(out, "0 sessions") {
				t.Fatalf("an unknown list was shown as empty:\n%s", out)
			}
			after, err := os.Lstat(sessions)
			if err != nil || after.Mode() != before.Mode() {
				t.Fatalf("doctor changed the path: %v, %v", before.Mode(), err)
			}
		})
	}
}

func mustChmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// replaceSessions puts a plain file (no target) or a link to target where the folder was.
func replaceSessions(t *testing.T, sessions, target string) {
	t.Helper()
	if err := os.Remove(sessions); err != nil {
		t.Fatal(err)
	}
	var err error
	if target == "" {
		err = os.WriteFile(sessions, nil, 0o600)
	} else {
		err = os.Symlink(target, sessions)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func checkDoctorNamesFolder(t *testing.T, home, state, name string) {
	t.Helper()
	line := "Zalki cannot use this folder: " + filepath.Join(state, name)
	out, diagnostic, err := execute(t, home, "", "--state", state, "doctor")
	if !errors.Is(err, errReported) {
		t.Fatalf("doctor ended %v: %s %s", err, out, diagnostic)
	}
	for _, want := range []string{line, "others cannot", "Wake limits"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+diagnostic, "could not collect") {
		t.Fatalf("no report:\n%s", out)
	}
	asJSON, _, err := execute(t, home, "", "--state", state, "doctor", "--json")
	if !errors.Is(err, errReported) || !strings.Contains(asJSON, line) {
		t.Fatalf("json report: %v\n%s", err, asJSON)
	}
}

// Every state folder, open to others or without the owner's write bit, is named
// once and the rest of the report is still given. The mode stays as it was.
func TestDoctorNamesEachStateFolderItCannotUse(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	for _, name := range []string{"sessions", "messages", "open-messages", "unread", "transactions", "commits", "events",
		"events/records", "runtimes", "watches", "flood", "wakes", "calls", "owners", "listen-records",
		"listen-offered", "foreign-hooks", "plugins", "logs", "listener-cycles",
		"admission", "admission/grok-v1", "transactions/grok-admission-v1"} {
		for _, mode := range []os.FileMode{0o755, 0o500, 0} {
			t.Run(name+" "+mode.String(), func(t *testing.T) { checkDoctorLeavesFolder(t, name, mode) })
		}
	}
}

func checkDoctorLeavesFolder(t *testing.T, name string, mode os.FileMode) {
	t.Helper()
	home := configTestHome(t)
	state := filepath.Join(t.TempDir(), "state")
	folder := filepath.Join(state, name)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	mustChmod(t, folder, mode)
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	checkDoctorNamesFolder(t, home, state, name)
	out, _, _ := execute(t, home, "", "--state", state, "doctor")
	if n := strings.Count(out, "Zalki cannot use this folder"); n != 1 {
		t.Fatalf("%d folder lines:\n%s", n, out)
	}
	info, err := os.Lstat(folder)
	if err != nil || info.Mode().Perm() != mode {
		t.Fatalf("doctor changed the folder: %v", err)
	}
}

// A notification state file that cannot be read is not called invalid, and
// nothing says to delete it.
func TestDoctorDoesNotAdviseDeletingAFileItCouldNotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	for name, close := range map[string]string{"closed folder": "plugins", "closed file": "plugins/.supervisor-notifications.json"} {
		t.Run(name, func(t *testing.T) {
			home := configTestHome(t)
			state := filepath.Join(t.TempDir(), "state")
			if err := os.MkdirAll(filepath.Join(state, "plugins"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(notifyPath(state), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			checkDoctorKeepsTheUnreadFile(t, home, state, filepath.Join(state, close))
		})
	}
}

func checkDoctorKeepsTheUnreadFile(t *testing.T, home, state, closed string) {
	t.Helper()
	mustChmod(t, closed, 0)
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	out, diagnostic, _ := execute(t, home, "", "--state", state, "doctor")
	for _, want := range []string{"cannot read " + shellQuote(notifyPath(state)), "do not delete it"} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q:\n%s%s", want, out, diagnostic)
		}
	}
	for _, unwanted := range []string{"is not valid", "(3) delete"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("report says %q:\n%s", unwanted, out)
		}
	}
}

// A private state file that is too large is not valid: the reset steps are the way out.
func TestDoctorGivesTheResetStepsForATooLargeNotificationState(t *testing.T) {
	home := configTestHome(t)
	state := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(filepath.Join(state, "plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notifyPath(state), bytes.Repeat([]byte("x"), notifyFileLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	out, diagnostic, _ := execute(t, home, "", "--state", state, "doctor")
	if !strings.Contains(out, "is not valid") || strings.Contains(out, "do not delete it") {
		t.Fatalf("report for a too large state file:\n%s%s", out, diagnostic)
	}
}
