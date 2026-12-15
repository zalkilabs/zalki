package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// A refused start can leave an exited runtime row. Only the exact live process
// of the requested actor can identify its helper; file order supplies no proof.
func agyLiveRuntimeRows(t *testing.T, w *agyWorld, conversation string) []bus.RuntimeInfo {
	t.Helper()
	root := filepath.Join(w.state, "runtimes")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var live []bus.RuntimeInfo
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		v, ok := agyReadRuntimeRow(t, filepath.Join(root, entry.Name()))
		if !ok || v.Role != "agy_listener" || len(v.Actors) != 1 || v.Actors[0] != "antigravity:"+conversation {
			continue
		}
		if agyRuntimeIsLive(t, v) {
			live = append(live, v)
		}
	}
	return live
}

func agyReadRuntimeRow(t *testing.T, path string) (bus.RuntimeInfo, bool) {
	t.Helper()
	var v bus.RuntimeInfo
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return v, false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v, true
}

func agyRuntimeIsLive(t *testing.T, v bus.RuntimeInfo) bool {
	t.Helper()
	if v.PID <= 0 {
		t.Fatal("runtime has no process ID")
	}
	if errors.Is(unix.Kill(v.PID, 0), unix.ESRCH) {
		return false
	}
	current, err := procwatch.Read(v.PID)
	if err != nil {
		if errors.Is(unix.Kill(v.PID, 0), unix.ESRCH) {
			return false
		}
		t.Fatal("cannot verify runtime liveness", err)
	}
	if v.Process == nil {
		t.Fatal("runtime has no exact process start")
	}
	return !current.Zombie && v.Process.PID == current.PID && v.Process.Start == current.Start
}

func requireAgyLiveHelper(t *testing.T, w *agyWorld, conversation string) int {
	t.Helper()
	rows := agyLiveRuntimeRows(t, w, conversation)
	if len(rows) != 1 {
		t.Fatalf("want exactly one live helper for the chat, got %d", len(rows))
	}
	pid := rows[0].PID
	if rows[0].Binary != w.binary {
		t.Fatal("helper is not running the selected binary")
	}
	if processGoneWithin(pid, 300*time.Millisecond) || !agyRuntimeIsLive(t, rows[0]) {
		t.Fatal("the positive helper exited", pid)
	}
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		t.Fatal("helper is not its own session leader", sid, pid, err)
	}
	current := sessionOf(t, w.state, conversation)
	if current.Listener == nil || current.Listener.Generation != current.Generation {
		t.Fatal("helper has no lease for the current registration")
	}
	return pid
}

func agyWaitForNoHelper(t *testing.T, w *agyWorld, conversation string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rows := agyLiveRuntimeRows(t, w, conversation)
		if len(rows) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("refused helper stayed live", rows[0].PID)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
