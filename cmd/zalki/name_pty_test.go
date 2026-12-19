//go:build darwin || linux

package main

import (
	"strings"
	"testing"
	"time"
)

// On a real terminal, y gives the name and anything else changes nothing. A
// program that drives a terminal can type y too: the question stops mistakes,
// not that, and this test shows the question works as the docs say.
func TestNameOnARealTerminal(t *testing.T) {
	binary := checkRealBinary(t)
	for _, marker := range []string{"ZALKI_ACTOR", "ZALKI_CAPABILITY", "CLAUDECODE", "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"} {
		t.Setenv(marker, "")
	}
	for _, c := range []struct {
		name, key, exit string
		files           int
	}{
		{"y", "y", "0", 1},
		{"Y", "Y", "0", 1},
		{"n", "n", "1", 0},
		{"Enter", "\r", "1", 0},
		{"Ctrl-C", "\x03", "1", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			state, ids := nameState(t)
			session := startPTYCommand(t, binary, state, "xterm-256color", "name", ids[0], "studio")
			deadline := time.After(15 * time.Second)
			session.waitFor(t, `Give the name "studio" to this chat? [y/N]`, deadline)
			if !strings.Contains(session.output(), "Chat  "+ids[0]+"  codex") {
				t.Fatalf("the screen does not show the full ID:\n%s", session.output())
			}
			typeUntilAnswered(t, session, c.key)
			session.assertExitThenShellGetsInput(t, c.exit)
			if files := nameFiles(t, state); len(files) != c.files {
				t.Fatalf("files = %v", files)
			}
			if c.exit == "0" && !strings.Contains(session.output(), `Done. "studio" reaches `+ids[0]+`.`) {
				t.Fatalf("output:\n%s", session.output())
			}
			if c.exit == "1" && !strings.Contains(session.output(), "Nothing changed.") {
				t.Fatalf("output:\n%s", session.output())
			}
		})
	}
}

// typeUntilAnswered types the key until the command has answered. Keys typed
// before the question is ready are thrown away, so one try can be too early.
func typeUntilAnswered(t *testing.T, session *ptySession, key string) {
	t.Helper()
	for range 100 {
		session.typeText(t, key)
		time.Sleep(150 * time.Millisecond)
		if out := session.output(); strings.Contains(out, "Done.") || strings.Contains(out, "Nothing changed.") {
			return
		}
	}
	t.Fatalf("the command did not answer:\n%s", session.output())
}

// A y that was typed before the question is shown does not answer it.
func TestNameIgnoresKeysTypedBeforeTheQuestion(t *testing.T) {
	binary := checkRealBinary(t)
	for _, marker := range []string{"ZALKI_ACTOR", "ZALKI_CAPABILITY", "CLAUDECODE", "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"} {
		t.Setenv(marker, "")
	}
	state, ids := nameState(t)
	session := startPTYCommand(t, binary, state, "xterm-256color", "name", ids[0], "studio")
	session.typeText(t, "y")
	session.waitFor(t, `Give the name "studio" to this chat? [y/N]`, time.After(15*time.Second))
	time.Sleep(500 * time.Millisecond)
	if strings.Contains(session.output(), "Done.") || len(nameFiles(t, state)) != 0 {
		t.Fatalf("a key typed before the question answered it:\n%s", session.output())
	}
	typeUntilAnswered(t, session, "n")
	session.assertExitThenShellGetsInput(t, "1")
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files = %v", files)
	}
}

// A terminal does not help an agent chat: the marker alone refuses.
func TestNameInAnAgentChatOnARealTerminalIsRefused(t *testing.T) {
	binary := checkRealBinary(t)
	for _, marker := range []string{"ZALKI_ACTOR", "CLAUDECODE", "CODEX_THREAD_ID"} {
		t.Run(marker, func(t *testing.T) {
			t.Setenv(marker, "value")
			state, ids := nameState(t)
			session := startPTYCommand(t, binary, state, "xterm-256color", "name", ids[0], "studio")
			session.assertExitThenShellGetsInput(t, "1")
			out := session.output()
			if strings.Contains(out, "[y/N]") || !strings.Contains(out, "runs inside an agent chat") || strings.Contains(out, "value") {
				t.Fatalf("output:\n%s", out)
			}
			if files := nameFiles(t, state); len(files) != 0 {
				t.Fatalf("files = %v", files)
			}
		})
	}
}
