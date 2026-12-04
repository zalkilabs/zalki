//go:build darwin || linux

package platform

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// groupWithChild starts a shell that leaves a child behind and writes the child's
// process id to a file, and returns the child's id.
func groupWithChild(t *testing.T, cmd *exec.Cmd, dir string) int {
	t.Helper()
	file := filepath.Join(dir, "child.pid")
	cmd.Args = []string{"sh", "-c", "sleep 60 & echo $! > " + file + "; wait"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if raw, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(raw)) != "" {
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
	}
	t.Fatal("the child did not start")
	return 0
}

func goneWithin(pid int, limit time.Duration) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return true
		}
	}
	return false
}

func TestGroupChildEndsTheWholeGroupWhenItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, "sh")
	GroupChild(cmd)
	grandchild := groupWithChild(t, cmd, t.TempDir())
	t.Cleanup(func() { _ = syscall.Kill(grandchild, syscall.SIGKILL) })
	if pgid, err := syscall.Getpgid(cmd.Process.Pid); err != nil || pgid != cmd.Process.Pid {
		t.Fatalf("the child is not the leader of its own group: %d %v", pgid, err)
	}
	cancel()
	_ = cmd.Wait()
	if !goneWithin(grandchild, 10*time.Second) {
		t.Fatal("a process of the group ran on after the cancel")
	}
}

func TestKillGroupEndsTheGroupOfADetachedChild(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sh")
	DetachChild(cmd)
	grandchild := groupWithChild(t, cmd, t.TempDir())
	t.Cleanup(func() { _ = syscall.Kill(grandchild, syscall.SIGKILL) })
	own, _ := unix.Getsid(0)
	if theirs, err := unix.Getsid(cmd.Process.Pid); err != nil || theirs == own || theirs != cmd.Process.Pid {
		t.Fatalf("the child is not in a session of its own: %d (ours %d) %v", theirs, own, err)
	}
	if err := KillGroup(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if !goneWithin(grandchild, 10*time.Second) {
		t.Fatal("a process of the group ran on after the kill")
	}
}

func TestOwnedByUserTellsMyFilesFromOthers(t *testing.T) {
	mine := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(mine, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(mine)
	if err != nil || !OwnedByUser(info) {
		t.Fatalf("my own file: %v %v", info, err)
	}
	if os.Getuid() == 0 {
		t.Skip("everything seems to be owned by root's own user")
	}
	root, err := os.Stat("/")
	if err != nil || OwnedByUser(root) {
		t.Fatalf("the root folder counts as mine: %v %v", root, err)
	}
}

func TestFDIsPipeSeesOnlyOpenPipes(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if !FDIsPipe(int(read.Fd())) || !FDIsPipe(int(write.Fd())) {
		t.Fatal("an open pipe is not a pipe")
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	if FDIsPipe(int(file.Fd())) {
		t.Fatal("a regular file is a pipe")
	}
	closed := int(read.Fd())
	_ = read.Close()
	_ = write.Close()
	_ = file.Close()
	if FDIsPipe(closed) || FDIsPipe(1<<20) || FDIsPipe(-1) {
		t.Fatal("a descriptor that is not open is a pipe")
	}
}

// After SilenceStdout a write to standard output goes nowhere, also when the
// reader of the pipe it was has gone (which would otherwise end the process with a
// signal).
func TestSilenceStdoutSurvivesAReaderThatHasGone(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved, err := syscall.Dup(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = redirectFD(saved, 1); _ = syscall.Close(saved) })
	if err := redirectFD(int(write.Fd()), 1); err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	_ = write.Close()
	if err := SilenceStdout(); err != nil {
		t.Fatal(err)
	}
	if n, err := syscall.Write(1, []byte("after the reader left\n")); err != nil || n == 0 {
		t.Fatalf("a write after SilenceStdout: %d %v", n, err)
	}
}
