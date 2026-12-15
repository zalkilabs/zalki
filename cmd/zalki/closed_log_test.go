package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// brokenLogs are ways in which the default log folder cannot take the log.
var brokenLogs = map[string]func(t *testing.T, logs string){
	"closed": func(t *testing.T, logs string) {
		t.Helper()
		mustMkdir(t, logs)
		mustChmod(t, logs, 0)
	},
	"shared": func(t *testing.T, logs string) {
		t.Helper()
		mustMkdir(t, logs)
		mustChmod(t, logs, 0o755)
	},
	"a file": func(t *testing.T, logs string) {
		t.Helper()
		if err := os.WriteFile(logs, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	},
	"a link that goes round": func(t *testing.T, logs string) {
		t.Helper()
		if err := os.Symlink(logs, logs); err != nil {
			t.Fatal(err)
		}
	},
}

func mustMkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func brokenLogState(t *testing.T, name string) (home, state string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	home = configTestHome(t)
	state = filepath.Join(t.TempDir(), "state")
	mustMkdir(t, state)
	logs := filepath.Join(state, "logs")
	brokenLogs[name](t, logs)
	t.Cleanup(func() { _ = os.Chmod(logs, 0o700) })
	return home, state
}

var closedLogHooks = map[string]string{
	"claude":      `{"session_id":"00000000-0000-4000-8000-000000000231","cwd":"/fixture","hook_event_name":"SessionStart","source":"startup","transcript_path":"/fixture/t.jsonl"}`,
	"codex":       `{"session_id":"00000000-0000-4000-8000-000000000232","cwd":"/fixture","hook_event_name":"SessionStart","source":"startup"}`,
	"cursor":      `{"conversation_id":"00000000-0000-4000-8000-000000000233","cwd":"/fixture","hook_event_name":"sessionStart"}`,
	"grok":        `{"hook_event_name":"SessionStart","session_id":"00000000-0000-4000-8000-000000000234","cwd":"/workspace","source":"new"}`,
	"antigravity": agyHookPayload("PreInvocation", "00000000-0000-4000-8000-000000000235"),
}

// Every client's hook works with a log that cannot be written, and prints what it
// prints with a good log: nothing about the log reaches the client or its model.
func TestHooksSayNothingAboutALogTheyCannotWrite(t *testing.T) {
	for name := range brokenLogs {
		for kind, input := range closedLogHooks {
			t.Run(name+"/"+kind, func(t *testing.T) {
				home, state := brokenLogState(t, name)
				out, diagnostic, err := execute(t, home, input, "--state", state, "--log-level", "debug", "hook", "--agent", kind)
				if err != nil || diagnostic != "" {
					t.Fatalf("hook: %v\nstderr: %s", err, diagnostic)
				}
				if strings.Contains(out, "logging.") || strings.Contains(out, `"app":"zalki"`) {
					t.Fatalf("log text on stdout: %s", out)
				}
			})
		}
	}
}

// executeWithStreams is execute with streams that close, as the MCP server asks.
func executeWithStreams(t *testing.T, home string, args ...string) (string, string, error) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	cmd := newRootCommand(home)
	cmd.SetIn(io.NopCloser(strings.NewReader("")))
	cmd.SetOut(closableBuffer{&out})
	cmd.SetErr(&diagnostic)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), diagnostic.String(), err
}

type closableBuffer struct{ *bytes.Buffer }

func (closableBuffer) Close() error { return nil }

// Other commands work too, and say once that the log is not written.
func TestCommandsWorkWithALogTheyCannotWrite(t *testing.T) {
	for name := range brokenLogs {
		for _, command := range []string{"list", "mcp", "doctor"} {
			t.Run(name+"/"+command, func(t *testing.T) { checkCommandWithBrokenLog(t, name, command) })
		}
	}
}

func checkCommandWithBrokenLog(t *testing.T, name, command string) {
	t.Helper()
	home, state := brokenLogState(t, name)
	out, diagnostic, err := executeWithStreams(t, home, "--state", state, "--log-level", "debug", command)
	if command != "doctor" && err != nil {
		t.Fatalf("%v\n%s%s", err, out, diagnostic)
	}
	if command == "doctor" && !strings.Contains(out, "Zalki cannot use this folder: "+filepath.Join(state, "logs")) {
		t.Fatalf("doctor does not name the folder: %v\n%s%s", err, out, diagnostic)
	}
	if got := strings.Count(diagnostic, `"logging.fallback"`); got > 1 {
		t.Fatalf("%d warnings:\n%s", got, diagnostic)
	}
	if command == "mcp" && strings.Contains(out, "logging.") {
		t.Fatalf("log text on the protocol stream: %s", out)
	}
}

func TestDoctorReportsAnUnwritableCustomLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	for name, makeBroken := range brokenLogs {
		t.Run(name, func(t *testing.T) {
			home := configTestHome(t)
			state := filepath.Join(t.TempDir(), "state")
			logDir := filepath.Join(t.TempDir(), "custom")
			makeBroken(t, logDir)
			t.Cleanup(func() { _ = os.Chmod(logDir, 0o700) })
			path := filepath.Join(logDir, "events.jsonl")
			out, _, _ := execute(t, home, "", "--state", state, "--log-file", path, "doctor")
			if !strings.Contains(out, "Zalki cannot write to this log file: "+path) ||
				!strings.Contains(out, "choose a different log file") {
				t.Fatalf("doctor did not name the log and the fix:\n%s", out)
			}
		})
	}
}

// The wake helpers print into a chat as the hooks do. A log sent to stderr on
// purpose still goes there.
func TestOnlyCommandsAClientReadsDropTheLogFallback(t *testing.T) {
	for name, quiet := range map[string]bool{
		"hook": true, "cursor-listen": true, "grok-listen": true, "agy-listen": true,
		"mcp": false, "list": false, "doctor": false,
	} {
		var diagnostic bytes.Buffer
		cmd := &cobra.Command{Use: name}
		cmd.SetErr(&diagnostic)
		if got := logFallback(cmd, "/fixture/zalki.log") == io.Discard; got != quiet {
			t.Errorf("%s: drops the fallback %v, want %v", name, got, quiet)
		}
		if logFallback(cmd, "-") != &diagnostic {
			t.Errorf("%s: a log on stderr was dropped", name)
		}
	}
}
