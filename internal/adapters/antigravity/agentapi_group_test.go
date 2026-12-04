//go:build darwin || linux

package antigravity

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestACallThatTakesTooLongIsEndedWithItsWholeGroup(t *testing.T) {
	previous := agentAPITimeout
	agentAPITimeout = 2 * time.Second
	t.Cleanup(func() { agentAPITimeout = previous })
	// The call leaves a child behind and writes its process id before it waits.
	env, dir := fakeAgy(t, "sleep 60 &\necho $! > \""+"$0.child\"\nwait")
	started := time.Now()
	result := sendWake(t.Context(), env)
	if result.kind != callUnknown || result.reason != ReasonUnknown || time.Since(started) > 10*time.Second {
		t.Fatalf("result %+v after %s", result, time.Since(started))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "agy.child"))
	if err != nil {
		t.Fatalf("the call did not leave its child: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
	}
	t.Fatal("a child of the call ran on after the timeout")
}
