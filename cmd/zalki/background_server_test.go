package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// zalki upgrade asks once before it restarts a client's background server that
// holds Zalki servers of an older build. The tests use a fake codex program and
// plain sleep processes as the old servers; the test process is their parent and
// stands for the background server. No real Codex program runs.

const restartQuestion = "Codex still runs an older Zalki. Restart the Codex service now? [y/N]"

const restartWords = "codex app-server daemon restart"

// The restart scripts get the PIDs of the old servers in $PIDS and the file that
// names the running background server in $DAEMON.
const (
	restartStops     = `kill $PIDS; echo 999999 > "$DAEMON"`
	restartStopsOnly = `kill $PIDS`
	restartFails     = `echo "cannot restart" >&2; exit 1`
	restartLies      = `echo 999999 > "$DAEMON"`
)

type serverBed struct {
	f       upgradeFixture
	log     string
	daemon  string
	actors  []string
	servers []*exec.Cmd
}

// newServerBed installs, then starts one old server for each thread.
func newServerBed(t *testing.T, threads int, restart string) serverBed {
	t.Helper()
	bed := serverBed{f: newUpgradeFixture(t, "", "")}
	dir := t.TempDir()
	bed.log, bed.daemon = filepath.Join(dir, "codex.log"), filepath.Join(dir, "daemon.pid")
	store, err := bus.NewStore(bed.f.state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	pids := make([]string, 0, threads)
	for range threads {
		actor := "codex:" + model.NewUUID()
		server := startOldServer(t, store, actor)
		bed.actors, bed.servers = append(bed.actors, actor), append(bed.servers, server)
		pids = append(pids, strconv.Itoa(server.Process.Pid))
	}
	script := "#!/bin/sh\n[ \"$1\" = app-server ] || exit 0\necho \"$@\" >> '" + bed.log + "'\nPIDS='" + strings.Join(pids, " ") + "'\nDAEMON='" + bed.daemon + "'\n" + restart + "\n"
	writeTestFile(t, filepath.Join(dir, "codex"), script, 0o700)
	writeTestFile(t, bed.daemon, strconv.Itoa(os.Getpid()), 0o600)
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	bed.recordServer(t, "codex")
	return bed
}

// recordServer replaces the adapter's own reading of the daemon record.
func (bed serverBed) recordServer(t *testing.T, program string) {
	t.Helper()
	previous := backgroundServerOf
	t.Cleanup(func() { backgroundServerOf = previous })
	backgroundServerOf = func(adapter agent.Adapter) (agent.BackgroundServer, bool) {
		raw, err := os.ReadFile(bed.daemon)
		if adapter.Descriptor().Label != "Codex" || err != nil {
			return agent.BackgroundServer{}, false
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
		return agent.BackgroundServer{PID: pid, Program: program, Restart: []string{"codex", "app-server", "daemon", "restart"}}, true
	}
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// startOldServer starts a process and records it as a Zalki MCP server whose
// loaded build is not the one on disk.
func startOldServer(t *testing.T, store bus.Store, actor string) *exec.Cmd {
	t.Helper()
	server := exec.CommandContext(t.Context(), "/bin/sleep", "600")
	startAndReap(t, server)
	recordOldServer(t, store, actor, server.Process.Pid)
	return server
}

func startAndReap(t *testing.T, command *exec.Cmd) {
	t.Helper()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = command.Wait(); close(done) }()
	t.Cleanup(func() { _ = command.Process.Kill(); <-done })
}

// recordOldServer writes the record of a running process as an old Zalki server.
func recordOldServer(t *testing.T, store bus.Store, actor string, pid int) {
	t.Helper()
	info, err := procwatch.Read(pid)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "zalki")
	writeTestFile(t, binary, "a newer build", 0o700)
	lease, err := store.TrackRuntime("mcp", actor)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir(), "runtimes", lease.Info().ID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]any{}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["pid"], record["binary"], record["loaded_build"] = info.PID, binary, strings.Repeat("0", 64)
	record["process"] = model.ProcessRef{PID: info.PID, Start: info.Start, Role: "zalki"}
	if raw, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, string(raw), 0o600)
}

// startOtherDaemon starts a second parent process with one old Zalki server
// under it, and gives the parent's PID.
func startOtherDaemon(t *testing.T, bed serverBed) int {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "child")
	parent := exec.CommandContext(t.Context(), "/bin/sh", "-c", "/bin/sleep 600 & echo $! > '"+pidFile+"'; wait")
	startAndReap(t, parent)
	var child int
	for end := time.Now().Add(10 * time.Second); child == 0; time.Sleep(20 * time.Millisecond) {
		raw, _ := os.ReadFile(pidFile)
		child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		if time.Now().After(end) {
			t.Fatal("no child process")
		}
	}
	t.Cleanup(func() {
		if process, err := os.FindProcess(child); err == nil {
			_ = process.Kill()
		}
	})
	store, err := bus.NewStore(bed.f.state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	recordOldServer(t, store, "codex:"+model.NewUUID(), child)
	return parent.Process.Pid
}

func (bed serverBed) upgrade(t *testing.T, terminal installChoice, answer string) string {
	t.Helper()
	withTerminal(t, terminal)
	out, diagnostic, err := executeBare(t, bed.f.home, answer, "upgrade", "--state", bed.f.state, "--config-only")
	if err != nil || !strings.HasPrefix(out, configOnlyDone+"\n") {
		t.Fatalf("upgrade: %v\n%s%s", err, out, diagnostic)
	}
	return out
}

func (bed serverBed) allRunning(t *testing.T) bool {
	t.Helper()
	for _, server := range bed.servers {
		info, err := procwatch.Read(server.Process.Pid)
		if err != nil || info.Zombie {
			return false
		}
	}
	return true
}

func wantText(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestUpgradeRestartsTheBackgroundServerOnlyOnYes(t *testing.T) {
	bed := newServerBed(t, 2, restartStops)
	markBusy(t, bed, bed.actors[0])
	out := bed.upgrade(t, installPlainLines, "y\n")
	wantText(t, out, "Busy: "+bed.actors[0]+"\n"+restartQuestion, "Restarting.\nRestarted.\n")
	if got := bed.f.logged(t, bed.log); got != "app-server daemon restart" || strings.Count(out, "[y/N]") != 1 || strings.Count(out, "Busy:") != 1 || bed.allRunning(t) {
		t.Fatalf("restart ran %q:\n%s", got, out)
	}
}

// markBusy registers the thread and records that it is working now.
func markBusy(t *testing.T, bed serverBed, actor string) {
	t.Helper()
	store, err := bus.NewStore(bed.f.state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := store.Register("codex", strings.TrimPrefix(actor, "codex:"), bed.f.home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(session.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
}

func TestUpgradeThatIsNotAnsweredYesLeavesTheBackgroundServer(t *testing.T) {
	for _, c := range []struct {
		name, answer, want string
		terminal           installChoice
		asks               int
	}{
		{name: "no", answer: "n\n", terminal: installPlainLines, asks: 1, want: "Not restarted. To restart later: " + restartWords + "\n"},
		{name: "enter", answer: "\n", terminal: installPlainLines, asks: 1, want: "Not restarted. To restart later: " + restartWords + "\n"},
		{name: "no terminal", answer: "y\n", terminal: installNoTerminal, want: "Codex still runs an older Zalki. To restart it: " + restartWords + "\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bed := newServerBed(t, 1, restartStops)
			out := bed.upgrade(t, c.terminal, c.answer)
			wantText(t, out, c.want)
			if got := bed.f.logged(t, bed.log); got != "" || strings.Count(out, "[y/N]") != c.asks || !bed.allRunning(t) {
				t.Fatalf("restart ran %q:\n%s", got, out)
			}
		})
	}
}

func TestUpgradeDoesNotTrustAFailedOrEmptyRestart(t *testing.T) {
	for _, c := range []struct{ name, restart, said string }{
		{"the command fails", restartFails, "Restart failed: cannot restart."},
		{"the command fails and says nothing", "exit 3", "Restart failed: exit status 3."},
		{"exit 0 but the old server still runs", restartLies, "Restart failed: the old Zalki servers still run."},
		{"the old server stops but no new background server comes", restartStopsOnly, "Restart not confirmed."},
	} {
		t.Run(c.name, func(t *testing.T) {
			bed := newServerBed(t, 1, c.restart)
			if _, _, err := executeBare(t, bed.f.home, "", "config", "set", "codex.daemon_check_wait", "300ms", "--state", bed.f.state); err != nil {
				t.Fatal(err)
			}
			out := bed.upgrade(t, installPlainLines, "y\n")
			wantText(t, out, c.said+" To restart: "+restartWords+"\n")
			if strings.Contains(out, "Restarted.") || bed.f.logged(t, bed.log) != "app-server daemon restart" {
				t.Fatalf("a restart that did not happen:\n%s", out)
			}
		})
	}
}

func TestUpgradeDoesNotTrustANewServerThatHoldsAnOldBuild(t *testing.T) {
	bed := newServerBed(t, 1, `kill $PIDS; cat "$DAEMON.next" > "$DAEMON"`)
	writeTestFile(t, bed.daemon+".next", strconv.Itoa(startOtherDaemon(t, bed)), 0o600)
	out := bed.upgrade(t, installPlainLines, "y\n")
	wantText(t, out, "Restart failed: the new background server still holds an old Zalki server. To restart: "+restartWords+"\n")
	if strings.Contains(out, "Restarted.") {
		t.Fatalf("an old server under the new one:\n%s", out)
	}
}

func TestUpgradeDryRunAndAnUpgradeInsideTheServerRestartNothing(t *testing.T) {
	bed := newServerBed(t, 1, restartStops)
	withTerminal(t, installPlainLines)
	out, _, err := executeBare(t, bed.f.home, "y\n", "upgrade", "--state", bed.f.state, "--config-only", "--dry-run")
	if err != nil || strings.Contains(out, "background server") || strings.Contains(out, "[y/N]") {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	previous := insideServer
	t.Cleanup(func() { insideServer = previous })
	insideServer = func(pid int) bool { return pid == os.Getpid() }
	out = bed.upgrade(t, installPlainLines, "y\n")
	wantText(t, out, "Codex still runs an older Zalki. From a terminal outside Codex, run "+restartWords+"\n")
	if strings.Contains(out, "[y/N]") || bed.f.logged(t, bed.log) != "" || !bed.allRunning(t) {
		t.Fatalf("inside the server:\n%s", out)
	}
}

func TestRunsUnderFollowsTheParents(t *testing.T) {
	parent, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	if !runsUnder(os.Getppid()) || (parent.PPID > 1 && !runsUnder(parent.PPID)) || runsUnder(os.Getpid()) {
		t.Fatal("this process runs under its parents only")
	}
}

// Under a server that is not confirmed, the usual advice stays.
func TestDoctorKeepsTheGenericNoteForAnUnconfirmedServer(t *testing.T) {
	old := bus.RuntimeInfo{PID: 42, NeedsRestart: true}
	report := bus.DiagnosticReport{Runtimes: []bus.RuntimeInfo{old}}
	for pid, notes := range map[int]int{0: 1, 7: 0} {
		hosted := []hostedServers{{server: agent.BackgroundServer{PID: pid}, runtimes: []bus.RuntimeInfo{old}}}
		if got := runtimeChecks(report, hosted); len(got) != notes {
			t.Errorf("server PID %d: %+v", pid, got)
		}
	}
}

// A restart that takes longer than the wait is left running, not stopped.
func TestUpgradeNeverStopsASlowRestart(t *testing.T) {
	done := filepath.Join(t.TempDir(), "done")
	bed := newServerBed(t, 1, "sleep 2; echo finished > '"+done+"'")
	if _, _, err := executeBare(t, bed.f.home, "", "config", "set", "codex.daemon_restart_wait", "200ms", "--state", bed.f.state); err != nil {
		t.Fatal(err)
	}
	out := bed.upgrade(t, installPlainLines, "y\n")
	wantText(t, out, "Restart still running. Check later with zalki doctor.\n")
	if strings.Contains(out, "To restart") || fileExists(t, done) {
		t.Fatalf("Zalki did not stop waiting early:\n%s", out)
	}
	for end := time.Now().Add(20 * time.Second); !fileExists(t, done); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the restart command was stopped")
		}
	}
}

func TestUpgradeSaysNothingWhenNoBackgroundServerIsAffected(t *testing.T) {
	for name, daemon := range map[string]string{"no background server": "", "it holds no old server": "1"} {
		t.Run(name, func(t *testing.T) {
			bed := newServerBed(t, 1, restartStops)
			writeTestFile(t, bed.daemon, daemon, 0o600)
			if daemon == "" {
				if err := os.Remove(bed.daemon); err != nil {
					t.Fatal(err)
				}
			}
			out := bed.upgrade(t, installPlainLines, "y\n")
			if strings.Contains(out, "background server") || strings.Contains(out, "[y/N]") || bed.f.logged(t, bed.log) != "" {
				t.Fatalf("nothing to restart:\n%s", out)
			}
		})
	}
}

func TestUpgradeOnlyNamesTheCommandWhenTheServerIsNotConfirmed(t *testing.T) {
	bed := newServerBed(t, 1, restartStops)
	self, err := procwatch.Executable(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, bed.daemon, "0", 0o600)
	bed.recordServer(t, filepath.Base(self))
	out := bed.upgrade(t, installPlainLines, "y\n")
	wantText(t, out, "Codex may still run an older Zalki. To restart it: "+restartWords+"\n")
	if strings.Contains(out, "[y/N]") || bed.f.logged(t, bed.log) != "" || !bed.allRunning(t) {
		t.Fatalf("not confirmed must not restart:\n%s", out)
	}
}

func TestDoctorNamesTheRestartCommandAndRestartsNothing(t *testing.T) {
	bed := newServerBed(t, 2, restartStops)
	out, diagnostic, err := executeBare(t, bed.f.home, "", "doctor", "--state", bed.f.state, "--json")
	var report struct {
		Checks []doctorCheck `json:"checks"`
	}
	if decodeErr := json.Unmarshal([]byte(out), &report); decodeErr != nil {
		t.Fatalf("doctor: %v %v\n%s%s", err, decodeErr, out, diagnostic)
	}
	check := findCheck(t, report.Checks, "its background server runs 2 Zalki servers of an older build")
	if check.Status != checkNote || check.Fix != "from a terminal outside Codex, run "+restartWords+"; details: https://github.com/zalkilabs/zalki/blob/main/docs/install.md#codex-background-service" {
		t.Fatalf("doctor note: %+v", check)
	}
	for _, other := range report.Checks {
		if strings.Contains(other.Name, "uses an older build") || strings.Contains(other.Name, "use an older build") {
			t.Fatalf("the same servers are also under the generic note: %+v", other)
		}
	}
	if bed.f.logged(t, bed.log) != "" || !bed.allRunning(t) {
		t.Fatal("doctor changed something")
	}
}

func TestOnlyThreadsKnownBusyNowAreNamed(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	recent, old := now.Add(-time.Minute).Format(time.RFC3339Nano), now.Add(-time.Hour).Format(time.RFC3339Nano)
	sessions := []model.SessionDiagnostic{
		{ID: "codex:a", Kind: "codex", Name: "Review", State: model.StateBusy, UpdatedAt: recent},
		{ID: "codex:b", Kind: "codex", State: model.StateApproval, UpdatedAt: recent},
		{ID: "codex:old-busy", Kind: "codex", State: model.StateBusy, UpdatedAt: old},
		{ID: "codex:old-approval", Kind: "codex", State: model.StateApproval, UpdatedAt: old},
		{ID: "codex:idle", Kind: "codex", State: model.StateReady, UpdatedAt: recent},
		{ID: "codex:retired", Kind: "codex", State: model.StateBusy, Retired: true, UpdatedAt: recent},
		{ID: "codex:exited", Kind: "codex", State: model.StateBusy, Liveness: model.LivenessExited, UpdatedAt: recent},
		{ID: "claude:f", Kind: "claude", State: model.StateBusy, UpdatedAt: recent},
	}
	got := strings.Join(busyThreads(sessions, "codex", bus.SessionLimits{BusyStaleAfter: 30 * time.Minute}, now), ", ")
	if want := "Review, codex:b"; got != want {
		t.Fatalf("busy threads %q, want %q", got, want)
	}
}

func TestAFailureReasonIsOneShortSafeLine(t *testing.T) {
	long := strings.Repeat("y", 300)
	for given, want := range map[string]string{
		"first line\nthe daemon is busy.\n": "the daemon is busy",
		"red \x1b[31mtext":                  `"red \x1b[31mtext"`,
		"trace\n" + long:                    long[:100] + "...",
	} {
		if got := shortReason(given); got != want {
			t.Errorf("shortReason(%q) = %q, want %q", given, got, want)
		}
	}
}

// An upgrade removes the old build's file, so a missing file counts as old.
func TestAProcessWhoseBinaryIsGoneRunsAnOldBuild(t *testing.T) {
	there := filepath.Join(t.TempDir(), "zalki")
	writeTestFile(t, there, "build", 0o700)
	gone := filepath.Join(t.TempDir(), "removed", "zalki")
	for _, c := range []struct {
		name    string
		runtime bus.RuntimeInfo
		old     bool
	}{
		{"the file changed", bus.RuntimeInfo{Binary: there, LoadedBuild: "a", NeedsRestart: true}, true},
		{"the file is gone", bus.RuntimeInfo{Binary: gone, LoadedBuild: "a"}, true},
		{"the file is the loaded build", bus.RuntimeInfo{Binary: there, LoadedBuild: "a"}, false},
		{"no loaded build on record", bus.RuntimeInfo{Binary: gone}, false},
		{"no binary on record", bus.RuntimeInfo{LoadedBuild: "a"}, false},
	} {
		if got := oldBuild(c.runtime); got != c.old {
			t.Errorf("%s: old %v, want %v", c.name, got, c.old)
		}
	}
}
