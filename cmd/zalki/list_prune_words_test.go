package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestListWordsShowOneLinePerSessionAndNoRawControlText(t *testing.T) {
	fake := &fakeDiagnostics{sessions: []model.Session{
		{ID: "claude:aaaa", Name: "Zara", State: model.StateBusy, Task: "fix the login bug"},
		{ID: "codex:bbbb", State: model.StateApproval, Task: "x\x1b[31m" + strings.Repeat("y", 80)},
		{ID: "cursor:cccc", Name: "Old", State: model.StateReady, Liveness: model.LivenessExited},
		{ID: "claude:dddd", Name: "Gone", State: model.StateReady, Retired: true},
	}}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 5 || !strings.HasPrefix(lines[0], "SESSION") {
		t.Fatalf("lines = %q", lines)
	}
	for i, want := range []string{"claude:aaaa", "Zara", "busy", "fix the login bug"} {
		if !strings.Contains(lines[1], want) {
			t.Fatalf("line 1 lacks %q (%d): %q", want, i, lines[1])
		}
	}
	if !strings.Contains(lines[2], "needs approval") || strings.Contains(out.String(), "\x1b") || !strings.Contains(lines[2], "...") {
		t.Fatalf("approval line or control text: %q", lines[2])
	}
	if !strings.Contains(lines[3], "exited") || !strings.Contains(lines[4], "retired") {
		t.Fatalf("exited/retired words: %q %q", lines[3], lines[4])
	}
	if strings.Contains(out.String(), "{") {
		t.Fatal("JSON in the words output")
	}
}

func TestListWordsForNoSessionsSayWhatToDoNext(t *testing.T) {
	cmd, out, _ := portCommand()
	if err := runList(cmd, &fakeDiagnostics{sessions: []model.Session{}}, false, false); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "No sessions are registered.\nNext: ") || strings.Count(got, "\n") != 2 {
		t.Fatalf("empty list = %q", got)
	}
}

func TestListFailureIsTwoLinesWithTheCauseBehindIt(t *testing.T) {
	fake := &fakeDiagnostics{listErr: errors.New("/very/private/path broke")}
	cmd, out, _ := portCommand()
	err := runList(cmd, fake, false, false)
	if !errors.Is(err, fake.listErr) || out.Len() != 0 || strings.Contains(errorLines(err), "private") || !strings.HasPrefix(errorLines(err), "Failed: ") || !strings.Contains(errorLines(err), "\nNext: ") {
		t.Fatalf("error %v output %q", err, out.String())
	}
}

func TestListSkippedRecordsWarnWithAMarkAndANextLine(t *testing.T) {
	for n, want := range map[int]string{1: "[note] 1 session record cannot be read, so it is not listed.\n", 3: "[note] 3 session records cannot be read, so they are not listed.\n"} {
		cmd, _, errOut := portCommand()
		if err := runList(cmd, &fakeDiagnostics{sessions: []model.Session{}, skipped: n}, false, false); err != nil {
			t.Fatal(err)
		}
		if got := errOut.String(); got != want+"Next: run zalki doctor to see why.\n" {
			t.Fatalf("warning for %d = %q", n, got)
		}
	}
}

func TestPruneWordsSayWhatHappenedAndHowToApply(t *testing.T) {
	item := bus.PruneItem{ID: "claude:a", Reason: "owner_exited"}
	report := bus.PruneReport{Sessions: []bus.PruneItem{item, item}, DeletedSessions: []bus.PruneItem{item}, Runtimes: []string{"r"}, DeletedLocks: []string{"l"}}
	for _, tc := range []struct {
		name   string
		report bus.PruneReport
		want   string
	}{
		{"nothing", bus.PruneReport{}, "Nothing to clean up.\n"},
		{"nothing in a preview", bus.PruneReport{DryRun: true}, "Nothing to clean up.\n"},
		{"done", report, "Done: retired 2 stale sessions, deleted 1 old retired record and removed 2 leftover files. Message history was kept.\n"},
		{"preview", withDryRun(report), "Preview only, nothing changed. It would retire 2 stale sessions, delete 1 old retired record and remove 2 leftover files.\nNext: to apply, run the same command without --dry-run.\n"},
		{"one file", bus.PruneReport{DeletedFlood: []string{"f"}}, "Done: removed 1 leftover file. Message history was kept.\n"},
	} {
		cmd, out, _ := portCommand()
		if err := printPrune(cmd, tc.report); err != nil || out.String() != tc.want {
			t.Fatalf("%s: %q err %v", tc.name, out.String(), err)
		}
	}
}

func withDryRun(report bus.PruneReport) bus.PruneReport {
	report.DryRun = true
	return report
}

func TestPruneFailureIsTwoLinesAndPrintsNothing(t *testing.T) {
	fake := &fakeDiagnostics{pruneErr: errors.New("/very/private/path locked")}
	cmd, out, _ := portCommand()
	err := runPrune(cmd, fake, false, nil, pruneWindows{retired: time.Hour}, false)
	if !errors.Is(err, fake.pruneErr) || out.Len() != 0 || strings.Contains(errorLines(err), "private") || !strings.HasPrefix(errorLines(err), "Failed: ") {
		t.Fatalf("error %v output %q", err, out.String())
	}
}

// The task cut is exact: up to 60 characters stay whole; a longer one keeps 57
// characters and "..." (60 in all); a character is never cut in the middle.
func TestShortenCutsAtExactlySixtyCharacters(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"short", "fix it", "fix it"},
		{"exactly 60", strings.Repeat("a", 60), strings.Repeat("a", 60)},
		{"61", strings.Repeat("a", 61), strings.Repeat("a", 57) + "..."},
		{"long", strings.Repeat("a", 200), strings.Repeat("a", 57) + "..."},
		{"multi-byte", strings.Repeat("é", 70), strings.Repeat("é", 57) + "..."},
	} {
		if got := shorten(tc.in, listTaskWidth); got != tc.want {
			t.Fatalf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if listTaskWidth != 60 {
		t.Fatalf("the list task width is %d, want 60", listTaskWidth)
	}
	fake := &fakeDiagnostics{sessions: []model.Session{{ID: "claude:aaaa", State: model.StateBusy, Task: strings.Repeat("b", 80)}}}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil || !strings.Contains(out.String(), "  "+strings.Repeat("b", 57)+"...\n") {
		t.Fatalf("list output %q err %v", out.String(), err)
	}
}

// A busy session with no hook for longer than the limit is listed as busy with
// the time, so nobody waits for a session that may be idle; a recent one is plain busy.
func TestListSaysHowLongABusySessionHasShownNoActivity(t *testing.T) {
	now := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	limits := bus.SessionLimits{BusyStaleAfter: 30 * time.Minute}
	for _, test := range []struct {
		name    string
		session model.Session
		limits  bus.SessionLimits
		want    string
	}{
		{"stale", model.Session{State: model.StateBusy, UpdatedAt: at(5*time.Hour + 3*time.Minute)}, limits, "busy (no activity for 5 h 3 min)"},
		{"recent", model.Session{State: model.StateBusy, UpdatedAt: at(10 * time.Minute)}, limits, "busy"},
		{"limit off", model.Session{State: model.StateBusy, UpdatedAt: at(5 * time.Hour)}, bus.SessionLimits{}, "busy"},
		{"ready with an old time", model.Session{State: model.StateReady, UpdatedAt: at(5 * time.Hour)}, limits, "ready"},
		{"approval keeps its word", model.Session{State: model.StateApproval, UpdatedAt: at(5 * time.Hour)}, limits, "needs approval"},
		{"retired", model.Session{State: model.StateBusy, Retired: true, UpdatedAt: at(5 * time.Hour)}, limits, "retired"},
	} {
		if got := sessionStateWord(test.session, test.limits, now); got != test.want {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
	old := model.Session{ID: "claude:aaaa", State: model.StateBusy, UpdatedAt: time.Now().Add(-5 * time.Hour).Format(time.RFC3339Nano)}
	cmd, out, _ := portCommand()
	if err := runList(cmd, &fakeDiagnostics{sessions: []model.Session{old}}, false, false); err != nil || !strings.Contains(out.String(), "busy (no activity for 5 h") {
		t.Fatalf("list output %q err %v", out.String(), err)
	}
	cmd, out, _ = portCommand()
	if err := runList(cmd, &fakeDiagnostics{sessions: []model.Session{old}}, true, false); err != nil || !strings.Contains(out.String(), `"state":"busy"`) || strings.Contains(out.String(), "no activity") {
		t.Fatalf("the JSON list changed: %q err %v", out.String(), err)
	}
}

// zalki list leaves out sessions of unknown owner that were idle for days, and
// says so on stderr with the way to show them. --all and --json show every row.
func TestListHidesIdleSessionsAndSaysHowToSeeThem(t *testing.T) {
	old := time.Now().Add(-100 * time.Hour).UTC().Format(time.RFC3339Nano)
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	sessions := []model.Session{
		{ID: "claude:recent", State: model.StateReady, UpdatedAt: recent},
		{ID: "codex:idle1", State: model.StateReady, UpdatedAt: old},
		{ID: "codex:idle2", State: model.StateBusy, UpdatedAt: old},
		{ID: "codex:prompt", State: model.StateApproval, UpdatedAt: old},
	}
	run := func(asJSON, all bool) (string, string) {
		cmd, out, errOut := portCommand()
		if err := runList(cmd, &fakeDiagnostics{sessions: sessions}, asJSON, all); err != nil {
			t.Fatal(err)
		}
		return out.String(), errOut.String()
	}
	out, errOut := run(false, false)
	if strings.Contains(out, "codex:idle") || !strings.Contains(out, "claude:recent") || !strings.Contains(out, "codex:prompt") {
		t.Fatalf("list output:\n%s", out)
	}
	wantNote := "[note] 2 idle sessions are hidden (no activity for more than 3 days, owner not known).\nNext: zalki list --all shows them; zalki prune --idle-older-than 336h retires the ones you do not need.\n"
	if !strings.HasSuffix(errOut, wantNote) {
		t.Fatalf("stderr %q, want it to end with %q", errOut, wantNote)
	}
	if out, errOut := run(false, true); !strings.Contains(out, "codex:idle1") || !strings.Contains(out, "codex:idle2") || strings.Contains(errOut, "hidden") {
		t.Fatalf("--all output:\n%s\nstderr %q", out, errOut)
	}
	if out, errOut := run(true, false); strings.Count(out, `"id"`) != 4 || strings.Contains(errOut, "hidden") {
		t.Fatalf("--json output %s stderr %q", out, errOut)
	}
	only := []model.Session{{ID: "codex:idle1", UpdatedAt: old}}
	cmd, out2, errOut2 := portCommand()
	if err := runList(cmd, &fakeDiagnostics{sessions: only}, false, false); err != nil || out2.String() != "No sessions have shown activity lately.\n" || !strings.Contains(errOut2.String(), "1 idle session is hidden") {
		t.Fatalf("all hidden: %q %q %v", out2.String(), errOut2.String(), err)
	}
}

// prune names the idle sessions it retires apart from stale ones.
func TestPruneSaysWhichSessionsWereIdle(t *testing.T) {
	report := bus.PruneReport{DryRun: true, Sessions: []bus.PruneItem{
		{ID: "claude:a", Reason: "owner_exited"}, {ID: "codex:b", Reason: model.IdleRetirementReason}, {ID: "codex:c", Reason: model.IdleRetirementReason},
	}}
	cmd, out, _ := portCommand()
	if err := printPrune(cmd, report); err != nil {
		t.Fatal(err)
	}
	want := "Preview only, nothing changed. It would retire 1 stale session and 2 idle sessions.\nNext: to apply, run the same command without --dry-run.\n"
	if out.String() != want {
		t.Fatalf("preview %q, want %q", out.String(), want)
	}
	report.DryRun = false
	cmd, out, _ = portCommand()
	if err := printPrune(cmd, report); err != nil || out.String() != "Done: retired 1 stale session and 2 idle sessions. Message history was kept.\n" {
		t.Fatalf("done %q %v", out.String(), err)
	}
}

func TestListShowsTheFolderOfEverySessionInOneRule(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	long := "/Volumes/work/" + strings.Repeat("deep/", 12) + "project"
	fake := &fakeDiagnostics{sessions: []model.Session{
		{ID: "claude:aaaa", State: model.StateReady, CWD: home},
		{ID: "codex:bbbb", State: model.StateReady, CWD: home + "/dev/web"},
		{ID: "cursor:cccc", State: model.StateReady, CWD: "/tmp/work"},
		{ID: "antigravity:dddd", State: model.StateReady, CWD: long},
		{ID: "claude:eeee", State: model.StateReady},
		{ID: "claude:ffff", State: model.StateReady, CWD: "/tmp/x\x1b[31my"},
	}}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 7 {
		t.Fatalf("lines = %q", lines)
	}
	header := strings.Fields(lines[0])
	if strings.Join(header, " ") != "SESSION NAME FOLDER STATE LAST ACTIVE TASK" {
		t.Fatalf("header = %q", lines[0])
	}
	column := strings.Index(lines[0], "FOLDER")
	cell := func(line string) string {
		end := strings.Index(line[column:], "  ")
		if end < 0 {
			return strings.TrimSpace(line[column:])
		}
		return line[column : column+end]
	}
	cut := cell(lines[4])
	if len([]rune(cut)) != 40 || !strings.HasPrefix(cut, "…") || !strings.HasSuffix(cut, "/deep/project") {
		t.Fatalf("a long folder is cut from the left and keeps its end: %q", cut)
	}
	for line, want := range map[int]string{1: "~", 2: "~/dev/web", 3: "/tmp/work", 5: "-"} {
		if got := cell(lines[line]); got != want {
			t.Fatalf("line %d folder = %q, want %q", line, got, want)
		}
	}
	if strings.Contains(out.String(), "\x1b") || !strings.Contains(lines[6], `"/tmp/x\x1b[31my"`) {
		t.Fatalf("control text in a folder: %q", lines[6])
	}
}

// shortenLeft counts characters, not bytes, and keeps a path of exactly the
// width whole.
func TestShortenLeftCountsCharactersAndKeepsTheEnd(t *testing.T) {
	for _, test := range []struct {
		name, in, want string
	}{
		{"exactly the width", strings.Repeat("a", 40), strings.Repeat("a", 40)},
		{"one over", "x" + strings.Repeat("a", 40), "…" + strings.Repeat("a", 39)},
		{"short", "/tmp/work", "/tmp/work"},
		{"wide characters, exactly the width", strings.Repeat("é", 40), strings.Repeat("é", 40)},
		{"wide characters, one over", "ü" + strings.Repeat("é", 40), "…" + strings.Repeat("é", 39)},
		{"wide characters that are 3 bytes each", strings.Repeat("日", 45), "…" + strings.Repeat("日", 39)},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := shortenLeft(test.in, listFolderWidth)
			if got != test.want || len([]rune(got)) > listFolderWidth {
				t.Errorf("shortenLeft = %q (%d characters), want %q", got, len([]rune(got)), test.want)
			}
		})
	}
}
