package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/platform"
)

// refusedRun runs "hook --agent claude" with a foreign input in a home whose state folder
// is there (as on a machine that uses Zalki) and returns the home and the state path.
func refusedRuns(t *testing.T, events ...string) (home, state string) {
	t.Helper()
	withoutClaudeVariables(t)
	home = configTestHome(t)
	state = filepath.Join(home, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		out, errOut, err := execute(t, home, foreignInput(event, false), "--state", state, "hook", "--agent", "claude")
		if err != nil || out != "" || errOut != "" {
			t.Fatalf("a foreign call was not quiet: %v %q %q", err, out, errOut)
		}
	}
	return home, state
}

type foreignDoctor struct {
	Checks []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Fix    string `json:"fix"`
	} `json:"checks"`
	Foreign []map[string]any `json:"foreign_hooks"`
}

func doctorJSON(t *testing.T, home, state string) (foreignDoctor, string) {
	t.Helper()
	out, _, _ := execute(t, home, "", "--state", state, "doctor", "--json")
	var report foreignDoctor
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("doctor --json is not JSON: %v\n%s", err, out)
	}
	return report, out
}

// The record and the doctor note, end to end: refused calls leave a count, and doctor says
// so in one plain line and in the JSON, without naming the other program or its input.
func TestDoctorShowsThatAnotherProgramRanTheHooks(t *testing.T) {
	home, state := refusedRuns(t, "SessionStart", "PostToolUse", "PostToolUse")
	report, raw := doctorJSON(t, home, state)
	assertOneForeignLine(t, report)
	assertForeignJSON(t, report)
	text, _, _ := execute(t, home, "", "--state", state, "doctor")
	if !strings.Contains(text, "Zalki ignored 3 Claude Code hook calls from another program (last: ") {
		t.Fatalf("%s", text)
	}
	// Nothing of the other program or its input is in either form.
	for _, secret := range []string{foreignSession, "/fixture", "workspaceRoot", "permissionMode", "hookEventName"} {
		if strings.Contains(raw, secret) || strings.Contains(text, secret) {
			t.Fatalf("doctor shows %q", secret)
		}
	}
}

func assertOneForeignLine(t *testing.T, report foreignDoctor) {
	t.Helper()
	var lines []string
	for _, check := range report.Checks {
		if strings.Contains(check.Name, "from another program") {
			lines = append(lines, check.Name)
			if check.Status != "note" || !strings.Contains(check.Fix, "unless you expected that program to be Claude") {
				t.Fatalf("%+v", check)
			}
		}
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Zalki ignored 3 Claude Code hook calls from another program (last: ") || !strings.HasSuffix(lines[0], "). This is expected when Grok Build runs those hooks. Zalki uses separate hooks for Grok Build.") {
		t.Fatalf("%q", lines)
	}
}

func assertForeignJSON(t *testing.T, report foreignDoctor) {
	t.Helper()
	if len(report.Foreign) != 1 {
		t.Fatalf("%v", report.Foreign)
	}
	row := report.Foreign[0]
	if len(row) != 7 || row["kind"] != "claude" || row["label"] != "Claude" || row["count"] != float64(3) {
		t.Fatalf("the JSON fields are fixed (kind, label, count, first, last, events, checks): %v", row)
	}
	events, _ := row["events"].(map[string]any)
	checks, _ := row["checks"].(map[string]any)
	if events["SessionStart"] != float64(1) || events["PostToolUse"] != float64(2) || checks["env"] != float64(3) || checks["transcript_path"] != float64(3) {
		t.Fatalf("%v %v", events, checks)
	}
}

// Without refused calls doctor has no such line and the JSON has an empty list.
func TestDoctorHasNoLineWithoutRefusedCalls(t *testing.T) {
	home, state := refusedRuns(t)
	report, _ := doctorJSON(t, home, state)
	for _, check := range report.Checks {
		if strings.Contains(check.Name, "Another program") {
			t.Fatalf("%q", check.Name)
		}
	}
	if report.Foreign == nil || len(report.Foreign) != 0 {
		t.Fatalf("the JSON field must be an empty list: %#v", report.Foreign)
	}
}

// A place without Zalki state is not given one by a refused call.
func TestARefusedCallWithoutStateLeavesNothing(t *testing.T) {
	withoutClaudeVariables(t)
	run := runClaudeHook(t, foreignInput("SessionStart", false))
	if run.err != nil || run.stdout != "" || run.stderr != "" {
		t.Fatalf("%v %q %q", run.err, run.stdout, run.stderr)
	}
	if _, err := os.Stat(run.state); !os.IsNotExist(err) {
		t.Fatalf("the state folder was created: %v", err)
	}
}

// A record that cannot be written never fails the hook; the problem is logged.
func TestARecordThatCannotBeWrittenDoesNotFailTheHook(t *testing.T) {
	withoutClaudeVariables(t)
	home := configTestHome(t)
	state := filepath.Join(home, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "foreign-hooks"), []byte("a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(home, "diagnostics", "events.jsonl")
	out, errOut, err := execute(t, home, foreignInput("SessionStart", false), "--state", state, "--log-level", "debug", "--log-file", logPath, "hook", "--agent", "claude")
	if err != nil || out != "" || errOut != "" {
		t.Fatalf("%v %q %q", err, out, errOut)
	}
	var unavailable int
	for _, row := range readLog(t, logPath) {
		if row["msg"] == "foreign.record_unavailable" {
			unavailable++
		}
	}
	if unavailable != 1 || len(refusedLines(readLog(t, logPath))) != 1 {
		t.Fatalf("want the refusal line and one warning: %v", readLog(t, logPath))
	}
}

// With the record lock held by another program, a refused hook still succeeds quietly: exit 0,
// no output, exactly one Warn line saying the record was dropped, and the count stays. The
// hook waits for the lock about 50 ms; the lock is held until the call has returned.
func TestARefusedHookWithTheRecordLockHeldIsDroppedAndLogged(t *testing.T) {
	home, state := refusedRuns(t, "SessionStart", "PostToolUse")
	release := holdLockFile(t, filepath.Join(state, "foreign-hooks", "claude.lock"))
	logPath := filepath.Join(home, "diagnostics", "events.jsonl")
	start := time.Now()
	out, errOut, err := execute(t, home, foreignInput("Stop", false), "--state", state, "--log-level", "debug", "--log-file", logPath, "hook", "--agent", "claude")
	waited := time.Since(start)
	release()
	if err != nil || out != "" || errOut != "" {
		t.Fatalf("%v %q %q", err, out, errOut)
	}
	rows := readLog(t, logPath)
	if warnings := unavailableWarnings(t, rows); warnings != 1 || len(refusedLines(rows)) != 1 {
		t.Fatalf("want the refusal line and one warning, got %d warnings: %v", warnings, rows)
	}
	if waited < 40*time.Millisecond {
		t.Fatalf("the hook did not wait for the lock: %v", waited)
	}
	report, _ := doctorJSON(t, home, state)
	if len(report.Foreign) != 1 || report.Foreign[0]["count"] != float64(2) {
		t.Fatalf("the count must stay at 2: %v", report.Foreign)
	}
}

// holdLockFile takes the lock of a file on a descriptor of its own, as another program would,
// and returns the release (also run at the end of the test).
func holdLockFile(t *testing.T, path string) (release func()) {
	t.Helper()
	fd, err := platform.OpenLockFile(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.LockExclusive(fd, true); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := platform.CloseLockFile(fd); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// unavailableWarnings counts the Warn lines that say a record write was dropped.
func unavailableWarnings(t *testing.T, rows []logLine) int {
	t.Helper()
	var n int
	for _, row := range rows {
		if row["msg"] != "foreign.record_unavailable" {
			continue
		}
		if row["level"] != "WARN" {
			t.Fatalf("level %v", row["level"])
		}
		n++
	}
	return n
}

// The line is shown for 30 days after the last call and says one time for one call.
func TestTheDoctorLineHasADisplayWindow(t *testing.T) {
	last := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	record := bus.ForeignHooks{Kind: "claude", Label: "Claude", Count: 1, First: last.Format(time.RFC3339), Last: last.Format(time.RFC3339)}
	if foreignHooksWindow != 30*24*time.Hour {
		t.Fatalf("the display window changed: update this test")
	}
	for name, c := range map[string]struct {
		now  time.Time
		want int
	}{
		"same day":     {last.Add(time.Hour), 1},
		"29 days":      {last.Add(29 * 24 * time.Hour), 1},
		"just inside":  {last.Add(foreignHooksWindow), 1},
		"just outside": {last.Add(foreignHooksWindow + time.Minute), 0},
		"a year later": {last.Add(365 * 24 * time.Hour), 0},
	} {
		if got := foreignHooksChecks([]bus.ForeignHooks{record}, c.now, false); len(got) != c.want {
			t.Errorf("%s: %d lines, want %d", name, len(got), c.want)
		}
	}
	got := foreignHooksChecks([]bus.ForeignHooks{record}, last.Add(time.Hour), false)
	if !strings.Contains(got[0].Name, "ran the Claude hooks at least 1 time (last") {
		t.Fatalf("%q", got[0].Name)
	}
	record.Count = 2
	if got := foreignHooksChecks([]bus.ForeignHooks{record}, last.Add(time.Hour), false); !strings.Contains(got[0].Name, "2 times (last") {
		t.Fatalf("%q", got[0].Name)
	}
	// A record without a usable time, or with no calls, shows nothing.
	if got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "claude", Label: "Claude", Count: 3, Last: "never"}, {Kind: "claude", Label: "Claude", Count: 0, Last: record.Last}}, last, false); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

// Another kind uses the same record and line: only the label differs.
func TestAnotherKindUsesTheSameLine(t *testing.T) {
	last := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "cursor", Label: "Cursor", Count: 4, Last: last.Format(time.RFC3339)}}, last, false)
	if len(got) != 1 || !strings.HasPrefix(got[0].Name, "Another program ran the Cursor hooks at least 4 times (last: ") || got[0].Kind != "cursor" {
		t.Fatalf("%+v", got)
	}
}

// With Grok Build offered, the Claude line says that the calls are expected: Grok Build runs the Claude
// Code hooks it finds. The other clients keep the usual line, and so does Claude when Grok Build is not offered.
func TestTheClaudeLineSaysGrokBuildRunsTheClaudeHooks(t *testing.T) {
	last := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	stamp := last.Format(time.RFC3339)
	for count, want := range map[int]string{
		1: "Zalki ignored 1 Claude Code hook call from another program (last: ",
		7: "Zalki ignored 7 Claude Code hook calls from another program (last: ",
	} {
		got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "claude", Label: "Claude", Count: count, Last: stamp}}, last, true)
		const tail = "). This is expected when Grok Build runs those hooks. Zalki uses separate hooks for Grok Build."
		if len(got) != 1 || !strings.HasPrefix(got[0].Name, want) || !strings.HasSuffix(got[0].Name, tail) || got[0].Status != checkNote || got[0].Kind != "claude" {
			t.Fatalf("count %d: %+v", count, got)
		}
	}
	got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "cursor", Label: "Cursor", Count: 4, Last: stamp}}, last, true)
	if len(got) != 1 || !strings.HasPrefix(got[0].Name, "Another program ran the Cursor hooks") {
		t.Fatalf("another client changed its line: %+v", got)
	}
}

// A Grok Build record whose refused calls were all starts of chats the client did not list yet does not
// blame another program; a mixed record keeps the usual line.
func TestTheGrokBuildLineForUnlistedStartsDoesNotBlameAnotherProgram(t *testing.T) {
	last := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	stamp := last.Format(time.RFC3339)
	got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "grok", Label: "Grok Build", Count: 3, Last: stamp, Checks: map[string]int{"not_listed": 3}}}, last, true)
	if len(got) != 1 || !strings.HasPrefix(got[0].Name, "Grok Build ran its start hook 3 times for a chat that the client did not list as open yet (last: ") || strings.Contains(got[0].Name, "another program") || got[0].Status != checkNote || got[0].Kind != "grok" {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got[0].Fix, "registered at its first prompt") {
		t.Fatalf("the fix does not say what happens next: %q", got[0].Fix)
	}
	for name, checks := range map[string]map[string]int{
		"mixed": {"not_listed": 2, "env": 1}, "env only": {"env": 3}, "none": nil,
	} {
		got := foreignHooksChecks([]bus.ForeignHooks{{Kind: "grok", Label: "Grok Build", Count: 3, Last: stamp, Checks: checks}}, last, true)
		if len(got) != 1 || !strings.HasPrefix(got[0].Name, "Another program ran the Grok Build hooks at least 3 times (last: ") {
			t.Fatalf("%s: %+v", name, got)
		}
	}
}
