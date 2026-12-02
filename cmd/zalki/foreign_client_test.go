package main

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const foreignSession = "00000000-0000-4000-8000-0000000000f1"

var claudeIdentityVariables = []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"}

// foreignHookEvents are the six events of the Claude hook settings.
var foreignHookEvents = []string{"SessionStart", "SessionEnd", "PermissionRequest", "PostToolUse", "UserPromptSubmit", "Stop"}

func withoutClaudeVariables(t *testing.T) {
	t.Helper()
	for _, name := range claudeIdentityVariables {
		t.Setenv(name, "")
	}
	t.Setenv("ZALKI_CAPTURE_CONTRACTS", "")
}

// foreignInput has the shape the other client documents (hookEventName in snake and Claude
// spelling, camel case ids, workspaceRoot, permissionMode). No real bytes of it were ever
// recorded; this is built from its documentation.
func foreignInput(event string, withTranscript bool) string {
	row := map[string]any{"hookEventName": strings.ToLower(event), "hook_event_name": event, "sessionId": foreignSession, "session_id": foreignSession,
		"cwd": "/fixture/workspace", "workspaceRoot": "/fixture/workspace", "timestamp": "2026-12-02T21:40:15Z", "permissionMode": "default"}
	if withTranscript {
		row["transcript_path"] = "/fixture/transcript.jsonl"
	}
	data, _ := json.Marshal(row)
	return string(data)
}

type logLine map[string]any

func readLog(t *testing.T, path string) []logLine {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var rows []logLine
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		var row logLine
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}

func refusedLines(rows []logLine) []logLine {
	var refused []logLine
	for _, row := range rows {
		if row["msg"] == "hook.refused" {
			refused = append(refused, row)
		}
	}
	return refused
}

// hookRun is what one run of "hook --agent claude" left behind.
type hookRun struct {
	stdout, stderr string
	err            error
	state, logPath string
}

func runClaudeHook(t *testing.T, input string) hookRun {
	t.Helper()
	home := t.TempDir()
	run := hookRun{state: filepath.Join(home, "state"), logPath: filepath.Join(home, "diagnostics", "events.jsonl")}
	run.stdout, run.stderr, run.err = execute(t, home, input, "--state", run.state, "--log-level", "debug", "--log-file", run.logPath, "hook", "--agent", "claude")
	return run
}

func noSessionFiles(t *testing.T, state string) {
	t.Helper()
	_ = filepath.Walk(state, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && (strings.Contains(path, "sessions") || strings.HasSuffix(path, ".json")) {
			t.Fatalf("a refused call left a record: %s", path)
		}
		return nil
	})
}

func TestForeignClientIsRefusedQuietlyForAllSixEvents(t *testing.T) {
	for _, event := range foreignHookEvents {
		for _, withTranscript := range []bool{false, true} {
			name := event + " without transcript path"
			want := "env,transcript_path"
			if withTranscript {
				name, want = event+" with transcript path", "env"
			}
			t.Run(name, func(t *testing.T) { assertForeignRefused(t, event, withTranscript, want) })
		}
	}
}

func assertForeignRefused(t *testing.T, event string, withTranscript bool, want string) {
	t.Helper()
	withoutClaudeVariables(t)
	t.Setenv("CLAUDE_PROJECT_DIR", "/fixture/workspace")
	t.Setenv("OTHER_CLIENT_HOOK_EVENT", strings.ToLower(event))
	t.Setenv("OTHER_CLIENT_SESSION_ID", foreignSession)
	run := runClaudeHook(t, foreignInput(event, withTranscript))
	if run.err != nil || run.stdout != "" || run.stderr != "" {
		t.Fatalf("a foreign call was not quiet: err=%v stdout=%q stderr=%q", run.err, run.stdout, run.stderr)
	}
	noSessionFiles(t, run.state)
	rows := readLog(t, run.logPath)
	refused := refusedLines(rows)
	if len(refused) != 1 || refused[0]["agent"] != "claude" || refused[0]["hook_event"] != event || refused[0]["foreign"] != want {
		t.Fatalf("want one hook.refused line for %s with foreign=%s, got %v", event, want, refused)
	}
	for _, row := range rows {
		if msg, _ := row["msg"].(string); strings.HasPrefix(msg, "hook.") && msg != "hook.refused" {
			t.Fatalf("a refused call logged %s", msg)
		}
	}
	data, _ := os.ReadFile(run.logPath)
	for _, secret := range []string{foreignSession, "/fixture", "transcript.jsonl"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("the log holds text of the foreign input: %s", secret)
		}
	}
}

func TestRefusedCallLogsOnlyFixedWordsForHostileInput(t *testing.T) {
	withoutClaudeVariables(t)
	hostile := `{"hook_event_name":"x::set-output name=action::rerun\naction=rerun","session_id":"::add-mask::abc\nfoo","cwd":"/fixture","transcript_path":"/t"}`
	run := runClaudeHook(t, hostile)
	if run.err != nil || run.stdout != "" || run.stderr != "" {
		t.Fatalf("not quiet: %v %q %q", run.err, run.stdout, run.stderr)
	}
	noSessionFiles(t, run.state)
	refused := refusedLines(readLog(t, run.logPath))
	if len(refused) != 1 || refused[0]["hook_event"] != "unknown" || refused[0]["foreign"] != "env" {
		t.Fatalf("hostile names reached the log: %v", refused)
	}
	data, _ := os.ReadFile(run.logPath)
	for _, bad := range []string{"set-output", "add-mask", "action=rerun"} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("the log holds hostile text: %s", bad)
		}
	}
}

func TestRefusedCallWritesNoContractCapture(t *testing.T) {
	withoutClaudeVariables(t)
	capture := filepath.Join(t.TempDir(), "capture")
	if err := os.Mkdir(capture, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZALKI_CAPTURE_CONTRACTS", capture)
	if run := runClaudeHook(t, foreignInput("SessionStart", true)); run.err != nil || run.stdout != "" || run.stderr != "" {
		t.Fatal(run.err, run.stdout, run.stderr)
	}
	if entries, _ := os.ReadDir(capture); len(entries) != 0 {
		t.Fatalf("a refused call was captured: %v", entries)
	}
}

func TestForeignInputThatCannotBeDecodedIsRefusedByTheEnvironmentAlone(t *testing.T) {
	withoutClaudeVariables(t)
	run := runClaudeHook(t, "this is not json")
	if run.err != nil || run.stdout != "" || run.stderr != "" {
		t.Fatalf("not quiet: %v %q %q", run.err, run.stdout, run.stderr)
	}
	if refused := refusedLines(readLog(t, run.logPath)); len(refused) != 1 || refused[0]["foreign"] != "env" {
		t.Fatalf("got %v", refused)
	}
	// A real Claude Code (it has an identity variable) keeps the decode error it has today.
	t.Setenv("CLAUDECODE", "1")
	if run := runClaudeHook(t, "this is not json"); run.err == nil || len(refusedLines(readLog(t, run.logPath))) != 0 {
		t.Fatalf("a real Claude's bad input was refused, not reported: %v", run.err)
	}
}

func TestRealClaudeCallsKeepTodaysBehaviour(t *testing.T) {
	realInput := `{"session_id":"` + foreignSession + `","cwd":"/fixture/workspace","hook_event_name":"SessionStart","source":"startup","transcript_path":"/fixture/transcript.jsonl"}`
	t.Run("without the messaging socket the register error stays", func(t *testing.T) {
		withoutClaudeVariables(t)
		t.Setenv("CLAUDECODE", "1")
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
		t.Setenv("CLAUDE_CODE_SESSION_ID", foreignSession)
		run := runClaudeHook(t, realInput)
		if run.err == nil || !strings.Contains(run.err.Error(), "absolute messaging socket path") || len(refusedLines(readLog(t, run.logPath))) != 0 {
			t.Fatalf("the guidance of a real Claude without a socket changed: %v", run.err)
		}
	})
	t.Run("a socket without the session id variable is a loud error", func(t *testing.T) {
		withoutClaudeVariables(t)
		t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "/fixture/1.sock")
		run := runClaudeHook(t, realInput)
		if run.err == nil || !strings.Contains(run.err.Error(), "identity missing") || len(refusedLines(readLog(t, run.logPath))) != 0 {
			t.Fatalf("an inherited socket was accepted or hidden: %v", run.err)
		}
		noSessionFiles(t, run.state)
	})
	t.Run("a different session id stays the loud mismatch error", func(t *testing.T) {
		withoutClaudeVariables(t)
		t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "/fixture/1.sock")
		t.Setenv("CLAUDE_CODE_SESSION_ID", "00000000-0000-4000-8000-0000000000f2")
		if run := runClaudeHook(t, realInput); run.err == nil || !strings.Contains(run.err.Error(), "identity mismatch") {
			t.Fatalf("the mismatch error changed: %v", run.err)
		}
	})
	t.Run("a call that has a variable but no transcript path is refused", func(t *testing.T) {
		withoutClaudeVariables(t)
		t.Setenv("CLAUDECODE", "1")
		run := runClaudeHook(t, foreignInput("SessionStart", false))
		if run.err != nil || run.stdout != "" || run.stderr != "" {
			t.Fatalf("not quiet: %v", run.err)
		}
		if refused := refusedLines(readLog(t, run.logPath)); len(refused) != 1 || refused[0]["foreign"] != "transcript_path" {
			t.Fatalf("got %v", refused)
		}
	})
}

func TestRefusedCallsAreLoggedAtInfoOnlyForTheSessionStart(t *testing.T) {
	for event, want := range map[string]int{"SessionStart": 1, "PostToolUse": 0, "Stop": 0, "SessionEnd": 0, "UserPromptSubmit": 0, "PermissionRequest": 0} {
		t.Run(event, func(t *testing.T) {
			withoutClaudeVariables(t)
			home := t.TempDir()
			logPath := filepath.Join(home, "diagnostics", "events.jsonl")
			if stdout, stderr, err := execute(t, home, foreignInput(event, true), "--state", filepath.Join(home, "state"), "--log-level", "info", "--log-file", logPath, "hook", "--agent", "claude"); err != nil || stdout != "" || stderr != "" {
				t.Fatal(err, stdout, stderr)
			}
			var rows []logLine
			if _, err := os.Stat(logPath); err == nil {
				rows = readLog(t, logPath)
			}
			if got := len(refusedLines(rows)); got != want {
				t.Fatalf("%s: %d hook.refused lines at info level, want %d", event, got, want)
			}
		})
	}
}
