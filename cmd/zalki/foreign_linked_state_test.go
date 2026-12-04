package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A refused hook call with a state folder that is a link ends quietly (no error, no output) and
// writes nothing into the folder the link points to; the log has one line that says why.
func TestARefusedHookWithALinkedStateFolderEndsQuietlyAndWritesNothing(t *testing.T) {
	withoutClaudeVariables(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, link := filepath.Join(home, "target"), filepath.Join(home, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(home, "diagnostics", "events.jsonl")
	stdout, stderr, err := executeBare(t, home, foreignInput("Stop", true), "--state", link, "--log-level", "warn", "--log-file", logPath, "hook", "--agent", "claude")
	if err != nil || stdout != "" || stderr != "" {
		t.Fatalf("the hook did not end quietly: %v %q %q", err, stdout, stderr)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("the link target holds %d entries (%v), want none", len(entries), err)
	}
	unavailable := 0
	for _, row := range readLog(t, logPath) {
		if row["msg"] == "foreign.record_unavailable" {
			unavailable++
		}
	}
	if unavailable != 1 {
		t.Fatalf("%d lines foreign.record_unavailable in the log, want one", unavailable)
	}
}
