//go:build darwin || linux

package antigravity

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A call that is stopped (by its timeout, or by the end of its context, which is
// the same mechanism) takes its whole group with it. The test waits until the
// call has left its child behind, so that no time bound decides the result.
func TestACallThatTakesTooLongIsEndedWithItsWholeGroup(t *testing.T) {
	env, dir := fakeAgy(t, "sleep 60 &\necho $! > \""+"$0.child\"\nwait")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan callResult, 1)
	go func() { done <- sendWake(ctx, env) }()
	var pid int
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		raw, err := os.ReadFile(filepath.Join(dir, "agy.child"))
		if parsed, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && convErr == nil {
			pid = parsed
			break
		}
	}
	if pid == 0 {
		t.Fatal("the call did not leave its child")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case result := <-done:
		if result.kind != callUnknown || result.reason != ReasonUnknown {
			t.Fatalf("result %+v", result)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("a stopped call did not return")
	}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
	}
	t.Fatal("a child of the call ran on after the call was stopped")
}
