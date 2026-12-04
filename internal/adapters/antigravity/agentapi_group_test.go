//go:build darwin || linux

package antigravity

import (
	"bufio"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestACallThatTakesTooLongIsEndedWithItsWholeGroup(t *testing.T) {
	env, dir := fakeAgy(t, `sh -c 'printf "%s\n" "$$" > "$1"; exec sleep 60' sh "$0.child" &
wait`)
	ready := openChildReadyFIFO(t, filepath.Join(dir, "agy.child"))
	defer ready.Close()
	if err := ready.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}

	// The test owns the timeout so it can start the clock after the child
	// signals. Disable the call's startup timer for this fixture only.
	previous := agentAPITimeout
	agentAPITimeout = math.MaxInt64
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan callResult, 1)
	go func() {
		defer close(done)
		done <- sendWake(ctx, env)
	}()
	defer func() {
		cancel()
		<-done
		agentAPITimeout = previous
	}()

	raw, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		t.Fatalf("child never signaled readiness: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid child PID %q", raw)
	}
	defer func() {
		if pid != 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	timeout := time.AfterFunc(2*time.Second, cancel)
	defer timeout.Stop()
	select {
	case result := <-done:
		if timeout.Stop() || result.kind != callUnknown || result.reason != ReasonUnknown {
			t.Fatalf("unexpected result from timed-out call: %+v", result)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a timed-out call did not return")
	}

	waitForAgyChildExit(t, pid)
	pid = 0
}

func waitForAgyChildExit(t *testing.T, pid int) {
	t.Helper()
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	reaped := time.NewTimer(5 * time.Second)
	defer reaped.Stop()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if err != nil {
			t.Fatalf("check child %d: %v", pid, err)
		}
		select {
		case <-poll.C:
		case <-reaped.C:
			t.Fatal("a child of the call ran on after the timeout")
		}
	}
}

func openChildReadyFIFO(t *testing.T, path string) *os.File {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep a writer open while waiting for the child's PID. Open the FIFO
	// nonblocking so Go can poll it with a read deadline on Darwin as well.
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	return os.NewFile(uintptr(fd), path)
}
