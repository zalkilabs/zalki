//go:build darwin || linux

package procwatch

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestExecutableOfThisProcessIsItsTestBinary(t *testing.T) {
	want, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err = filepath.EvalSymlinks(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Executable(os.Getpid())
	if err != nil || got != want {
		t.Fatalf("executable %q (%v), want %q", got, err, want)
	}
	if !filepath.IsAbs(got) {
		t.Fatalf("executable %q is not absolute", got)
	}
}

func TestExecutableRefusesAnImpossibleOrMissingProcess(t *testing.T) {
	for _, pid := range []int{0, -1} {
		if _, err := Executable(pid); err == nil {
			t.Fatalf("pid %d gave an executable", pid)
		}
	}
	// A process id above any real one does not exist.
	if path, err := Executable(1 << 30); err == nil {
		t.Fatalf("a missing process gave %q", path)
	}
}

// The file is told with every link resolved, also when the process was started
// through a linked folder.
func TestExecutableResolvesTheLinksOfTheStartPath(t *testing.T) {
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep command")
	}
	want, err := filepath.EvalSymlinks(sleep)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-folder")
	if err := os.Symlink(filepath.Dir(sleep), link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(link, "sleep"), "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	var got string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got, err = Executable(cmd.Process.Pid); err == nil && got != "" {
			break
		}
	}
	if err != nil || got != want {
		t.Fatalf("executable %q (%v), want %q", got, err, want)
	}
}
