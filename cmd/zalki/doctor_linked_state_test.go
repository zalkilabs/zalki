package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// linkedStateFolders makes a state folder that is reached through a symbolic link: link/state is
// the spelling a user gives, real/state is the real one. The temporary folder is made canonical
// first, because on some systems it is itself under a link.
func linkedStateFolders(t *testing.T) (root, linked, resolved string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realParent, link := filepath.Join(root, "real"), filepath.Join(root, "link")
	if err := os.Mkdir(realParent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, link); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(link, "state"), filepath.Join(realParent, "state")
}

// A state folder reached through a link is a note that says why the files were not checked, names
// the path and the real path, and does not send the user to zalki upgrade, which cannot change
// the spelling of the path.
func TestRecordCheckSaysWhenTheStateFolderIsReachedThroughALink(t *testing.T) {
	_, linked, resolved := linkedStateFolders(t)
	if err := os.MkdirAll(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	check := recordCheck("unsafe_file", linked)
	for _, want := range []string{"Zalki's installed files were not checked: " + linked + " is reached through a symbolic link (real path " + resolved + "). Zalki works with it."} {
		if check.Name != want {
			t.Fatalf("name = %q, want %q", check.Name, want)
		}
	}
	if check.Status != checkNote || check.Fix != "To let doctor check them, run zalki uninstall, then zalki install with the real path." || strings.Contains(check.Fix, "upgrade") {
		t.Fatalf("check = %+v", check)
	}
}

// Only an unsafe record of a linked state folder gets the note: every other case keeps its words.
func TestRecordCheckKeepsItsWordsWhenTheStateFolderIsNotLinked(t *testing.T) {
	root, linked, resolved := linkedStateFolders(t)
	if err := os.MkdirAll(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct{ reason, state string }{
		"an unsafe record in a real folder":   {"unsafe_file", resolved},
		"an unsafe record, folder unknown":    {"unsafe_file", ""},
		"an unsafe record, folder is missing": {"unsafe_file", filepath.Join(root, "missing")},
		"another reason, linked folder":       {"invalid_data", linked},
	} {
		if check := recordCheck(test.reason, test.state); check.Status != checkProblem || !strings.Contains(check.Fix, "zalki upgrade") {
			t.Errorf("%s: %+v", name, check)
		}
	}
}

// The note does not make the doctor fail: Zalki works with a linked state folder.
func TestALinkedStateFolderDoesNotFailTheDoctor(t *testing.T) {
	_, linked, resolved := linkedStateFolders(t)
	if err := os.MkdirAll(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	facts := healthyFacts()
	facts.recordReason, facts.stateDir = "unsafe_file", linked
	checks := coreChecks(facts)
	if s := summarize(checks); s.Problems != 0 {
		t.Fatalf("summary %+v, want no problem", s)
	}
	if c := findCheck(t, checks, "Zalki's installed files were not checked"); c.Status != checkNote {
		t.Fatalf("check %+v", c)
	}
}

// A state folder that is itself a link is refused, as before, but list and doctor say why and
// name the real path, and do not send the user to the doctor.
func TestListAndDoctorNameAStateFolderThatIsASymbolicLink(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolved, link := filepath.Join(root, "real"), filepath.Join(root, "link")
	if err := os.Mkdir(resolved, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(resolved, link); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"list", "doctor"} {
		_, _, err := executeBare(t, root, "", command, "--state", link)
		got := errorLines(err)
		want := "Failed: state directory is a symbolic link: " + link + "; use its real path " + resolved + " with --state or ZALKI_STATE\nNext: run the command again with --state " + resolved
		if err == nil || got != want || strings.Contains(got, "run zalki doctor") {
			t.Errorf("%s: got %q, want %q", command, got, want)
		}
	}
	if _, _, err := executeBare(t, root, "", "list", "--state", resolved); err != nil {
		t.Fatalf("the real path does not work: %v", err)
	}
}

// The program the user runs, with a state folder reached through a link in a temporary home:
// install works, and the doctor gives the note and exit status 0 instead of a problem that
// sends the user to zalki upgrade.
func TestDoctorWithAStateFolderThroughALinkActualCLI(t *testing.T) {
	binary := checkRealBinary(t)
	root, linked, resolved := linkedStateFolders(t)
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	addFakeClient(t, home, "claude", "2.1.333 (Claude Code)")
	run := func(args ...string) (string, int) {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, append([]string{"--state", linked}, args...)...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + filepath.Join(home, "bin"), "LANG=C"}
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String(), code
	}
	if out, code := run("install", "--yes"); code != 0 {
		t.Fatalf("install through a link: exit %d\n%s", code, out)
	}
	out, code := run("doctor")
	for _, want := range []string{"were not checked", linked, resolved, "reached through a symbolic link", "To let doctor check them, run zalki uninstall, then zalki install with the real path."} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
	if code != 0 || strings.Contains(out, "run zalki upgrade") || strings.Contains(out, "[problem]") {
		t.Fatalf("doctor exit %d, output:\n%s", code, out)
	}
}

// The same through the command in the test process: the doctor reads the state folder as the user
// spelled it, finds the link, and gives the note. This test does not need the built program.
func TestDoctorWithAStateFolderThroughALink(t *testing.T) {
	root, linked, resolved := linkedStateFolders(t)
	home := filepath.Join(root, "home")
	for _, name := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR", "XDG_CONFIG_HOME"} {
		t.Setenv(name, "")
	}
	addFakeClient(t, home, "claude", "2.1.333 (Claude Code)")
	t.Setenv("PATH", filepath.Join(home, "bin"))
	if _, _, err := executeBare(t, home, "", "install", "--yes", "--state", linked); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "doctor", "--state", linked)
	if err != nil {
		t.Fatalf("doctor failed: %v\n%s", err, out)
	}
	for _, want := range []string{"Zalki's installed files were not checked: " + linked + " is reached through a symbolic link (real path " + resolved + "). Zalki works with it.", "To let doctor check them, run zalki uninstall, then zalki install with the real path."} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "zalki upgrade") || strings.Contains(out, "[problem]") {
		t.Fatalf("doctor output has a problem or an upgrade hint:\n%s", out)
	}
}
