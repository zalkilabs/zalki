package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/install"
)

// A repeated install changes nothing: it says so, and prints no client notice.
func TestInstallThatChangesNothingSaysSoAndPrintsNoNotice(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor", ".gemini/config", ".grok")
	state := filepath.Join(home, "state")
	first, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err != nil || !strings.Contains(first, installNextNote) || !strings.Contains(first, cursorNoticeForTest) {
		t.Fatalf("first install: %q %v", first, err)
	}
	second, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err != nil || !strings.HasSuffix(second, installNothingNote) || strings.Contains(second, "Updated:") ||
		strings.Contains(second, "Antigravity: restart") || strings.Contains(second, "Codex: restart Codex") || strings.Contains(second, "Cursor: in each") {
		t.Fatalf("second install: %q %v", second, err)
	}
}

// Only the clients whose files an install changed print their notice.
func TestInstallPrintsTheNoticeOnlyOfTheClientThatChanged(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor", ".gemini/config", ".grok")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, ".cursor", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err != nil || !strings.Contains(out, installNextNote) || !strings.Contains(out, cursorNoticeForTest) ||
		strings.Contains(out, "Antigravity: restart") || strings.Contains(out, "Codex: restart Codex") {
		t.Fatalf("install after one client changed: %q %v", out, err)
	}
}

// With no session registered, doctor says what to do next.
func TestDoctorSaysWhatToDoWhenNoSessionIsRegistered(t *testing.T) {
	checks := sessionChecks(bus.DiagnosticReport{})
	if len(checks) == 0 || checks[0].Name != "No sessions are registered yet" || checks[0].Status != checkOK ||
		checks[0].Fix != "start a new session in a client, then run zalki doctor again" {
		t.Fatalf("checks = %+v", checks)
	}
}

// The commands that clients run are not listed in --help, and they still work.
func TestHelpHidesTheCommandsThatClientsRun(t *testing.T) {
	home := presenceHome(t)
	out, _, err := executeBare(t, home, "", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, hidden := range []string{"mcp", "hook", "cursor-listen", "send"} {
		for _, line := range strings.Split(out, "\n") {
			if fields := strings.Fields(line); len(fields) > 0 && fields[0] == hidden {
				t.Errorf("--help lists %q: %q", hidden, line)
			}
		}
	}
	for _, shown := range []string{"install", "doctor", "upgrade", "config"} {
		if !strings.Contains(out, "\n  "+shown+" ") {
			t.Errorf("--help does not list %q:\n%s", shown, out)
		}
	}
	for _, hidden := range []string{"mcp", "hook", "cursor-listen", "send"} {
		if help, _, err := executeBare(t, home, "", hidden, "--help"); err != nil || help == "" {
			t.Errorf("%s --help: %q %v", hidden, help, err)
		}
	}
}

// A client that is skipped because its file cannot be used is not "nothing to
// change": the run ends with the skip's own Next line and no "Nothing to change".
func TestInstallThatOnlySkipsAClientDoesNotSayNothingToChange(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor", ".gemini/config", ".grok")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.WriteFile(broken, []byte(`{"zalki": {"a": 1 "b": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err == nil || !strings.HasPrefix(err.Error(), "skipped Antigravity:") {
		t.Fatalf("error %v; want a non-zero exit that names the skipped client", err)
	}
	if !strings.Contains(out, "Skipped Antigravity: "+broken) || !strings.HasSuffix(out, "Next: fix that file, then run zalki install.\n") ||
		strings.Contains(out, "Nothing to change") || strings.Count(out, "Next:") != 1 {
		t.Fatalf("output:\n%s", out)
	}
}

// With a client skipped and another changed, the run has ONE Next line: fix the
// file, then the restart and the steps.
func TestInstallThatSkipsAClientAndChangesAnotherHasOneNextLine(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".gemini/config")
	broken := filepath.Join(home, ".gemini", "config", "hooks.json")
	if err := os.WriteFile(broken, []byte(`{"zalki": {"a": 1 "b": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", filepath.Join(home, "state"), "--yes")
	if err == nil {
		t.Fatal("no error for a skipped client")
	}
	const want = "Next: fix the file named above and run zalki install again; then restart your clients (or start new sessions), do the steps below, then run zalki doctor.\n"
	if strings.Count(out, "Next:") != 1 || !strings.Contains(out, want) || strings.Contains(out, "Next: fix that file") {
		t.Fatalf("output:\n%s", out)
	}
	if strings.Index(out, "Skipped Antigravity") > strings.Index(out, want) || strings.Index(out, want) > strings.Index(out, "Codex: restart Codex") {
		t.Fatalf("the Next line is not between the skip note and the steps:\n%s", out)
	}
}

// With no client that has a step, the line does not point to steps below. All four built-in clients
// have a step now, so no real install reaches this line; it is pinned on the function that chooses it,
// word for word, so that the path cannot rot.
func TestInstallLineHasNoStepsBelowWhenNoClientHasAStep(t *testing.T) {
	changed := install.Report{Paths: []string{"/home/someone/.client/settings.json"}}
	skipped := install.Report{Paths: changed.Paths, Skipped: []install.SkippedClient{{Name: "Cursor"}}}
	for name, test := range map[string]struct {
		report install.Report
		steps  bool
		want   string
	}{
		"changed, no step": {changed, false, "Next: restart your clients, then run zalki doctor."},
		"changed, a step":  {changed, true, "Next: restart your clients (or start new sessions), do the steps below, then run zalki doctor."},
		"skipped, no step": {skipped, false, "Next: fix the file named above and run zalki install again; then restart your clients, then run zalki doctor."},
		"skipped, a step":  {skipped, true, "Next: fix the file named above and run zalki install again; then restart your clients (or start new sessions), do the steps below, then run zalki doctor."},
		"nothing changed":  {install.Report{}, false, "Nothing to change. Run zalki doctor to check the setup."},
	} {
		if got := installNextLine(test.report, test.steps); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
	if got := installNextLine(changed, false); got+"\n" != installNextNoStepsNote || strings.Contains(got, "steps below") {
		t.Errorf("the no-steps line of the tests drifted from the code: %q", got)
	}
}
