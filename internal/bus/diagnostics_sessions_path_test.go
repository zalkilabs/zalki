package bus

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// Only a private state folder has its folders judged: a refused state folder
// keeps its own message, and a missing folder is made when Zalki needs it.
func TestUnusableStateFoldersJudgesOnlyPresentPathsInAPrivateState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := unusableStateFolders(state); got != nil {
		t.Fatalf("empty state: %v", got)
	}
	if err := os.WriteFile(filepath.Join(state, sessionsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := unusableStateFolders(state); !slices.Equal(got, []string{sessionsDir}) {
		t.Fatalf("a plain file: %v", got)
	}
	if err := os.Chmod(state, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := unusableStateFolders(state); got != nil {
		t.Fatalf("refused state folder: %v", got)
	}
}

// Without the runtime records every Zalki process would look untracked, so the
// report names none.
func TestDiagnosticsNamesNoUntrackedProcessWithoutRuntimeRecords(t *testing.T) {
	if os.Getenv("ZALKI_TEST_STAND_IN") == "1" {
		time.Sleep(time.Minute)
		return
	}
	store := fixtureStore(t)
	pid := startStandInZalki(t)
	named := func() bool {
		report, err := store.Diagnostics(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(report.UntrackedProcesses, func(p model.ProcessRef) bool { return p.PID == pid })
	}
	if !named() {
		t.Fatal("the stand-in process is not listed with a healthy state")
	}
	runtimes := filepath.Join(store.dir, "runtimes")
	if err := os.MkdirAll(runtimes, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtimes, 0o755); err != nil {
		t.Fatal(err)
	}
	if named() {
		t.Fatal("a process was called untracked without the runtime records")
	}
}

// startStandInZalki runs a copy of this test program under the name "zalki".
func startStandInZalki(t *testing.T) int {
	t.Helper()
	source, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	path := filepath.Join(t.TempDir(), "zalki")
	target, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(target, source); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestDiagnosticsNamesNoUntrackedProcessWithoutRuntimeRecords$")
	cmd.Env = []string{"ZALKI_TEST_STAND_IN=1"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}
