package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// finishedHost runs a stand-in for the plugin host that writes text to its log
// file and ends by the given shell command. It has ended when this returns.
func finishedHost(t *testing.T, text, ending string) *exec.Cmd {
	t.Helper()
	log, err := os.Create(filepath.Join(t.TempDir(), "host-"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "printf '%s\\n' \"$1\"; "+ending, "sh", text)
	cmd.Stdout, cmd.Stderr = log, log
	_ = cmd.Run() // a non-zero end is the point
	return cmd
}

// The report of a host that did not stop cleanly names how it ended and shows
// its log, without a long hex run (a capability, a key or a hash) and bounded.
func TestPluginOwnerHostReportNamesTheEndAndShowsTheLog(t *testing.T) {
	capability := strings.Repeat("0123456789abcdef", 4) + "-" + strings.Repeat("fedcba98", 3)
	messageID := "2f6a2c1e-0f4d-4c7e-9b53-6b0f9d1a7e42"
	t.Run("exit code", func(t *testing.T) {
		report := pluginOwnerHostReport(finishedHost(t, "zalki: plugin stop failed "+capability+" for "+messageID, "exit 7"))
		for _, want := range []string{"exit status 7", "exit code 7", "zalki: plugin stop failed", messageID, "<hidden>"} {
			if !strings.Contains(report, want) {
				t.Errorf("the report lacks %q: %s", want, report)
			}
		}
		if strings.Contains(report, capability[:40]) || strings.Contains(report, "signal ") {
			t.Errorf("the report shows a capability or a signal that is not there: %s", report)
		}
	})
	t.Run("signal", func(t *testing.T) {
		report := pluginOwnerHostReport(finishedHost(t, "gone", "kill -TERM $$"))
		for _, want := range []string{"exit code -1", "signal 15", "terminated", "gone"} {
			if !strings.Contains(report, want) {
				t.Errorf("the report lacks %q: %s", want, report)
			}
		}
	})
	t.Run("long log", func(t *testing.T) {
		report := pluginOwnerHostReport(finishedHost(t, strings.Repeat("x", 3*maxHostLogShown), "exit 1"))
		if !strings.Contains(report, "...(cut)") || len(report) > 2*maxHostLogShown {
			t.Errorf("the log was not cut: %d bytes", len(report))
		}
	})
	t.Run("no log file", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 2")
		cmd.Stdout = &bytes.Buffer{}
		_ = cmd.Run()
		if report := pluginOwnerHostReport(cmd); !strings.Contains(report, "exit code 2") || !strings.Contains(report, "not available") {
			t.Errorf("report %q", report)
		}
	})
}
