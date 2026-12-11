package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// Install and upgrade set up Grok Build when its folder is there, and leave it alone when it is not.
func TestInstallSetsUpGrokBuildOnlyWhereItsFolderIs(t *testing.T) {
	home := presenceHome(t, ".claude")
	state := filepath.Join(home, "state")
	out, diagnostic, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err != nil || !strings.Contains(out+diagnostic, laterClientLine) {
		t.Fatalf("a home without the client: %q %q %v", out, diagnostic, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".grok")); !os.IsNotExist(err) {
		t.Fatalf("a folder was made for a client that is not there (%v)", err)
	}
	home = presenceHome(t, ".claude", ".grok")
	state = filepath.Join(home, "state")
	out, diagnostic, err = executeBare(t, home, "", "install", "--state", state, "--yes")
	if err != nil || !strings.Contains(out, "Updated: "+filepath.Join(home, ".grok", "hooks", "zalki.json")) {
		t.Fatalf("a home with the client: %q %q %v", out, diagnostic, err)
	}
	for _, name := range []string{"config.toml", "hooks/zalki.json", "skills/zalki-connect/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(home, ".grok", filepath.FromSlash(name))); err != nil {
			t.Fatalf("install did not write %s: %v", name, err)
		}
	}
}

// runWithEnvironment runs the real zalki binary with exactly this environment and returns stdout,
// stderr and the exit code.
func runWithEnvironment(t *testing.T, binary string, env []string, input string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("running %v: %v", args, err)
		}
		code = exit.ExitCode()
	}
	return stdout.String(), stderr.String(), code
}

// grokInstalledHome makes a home with the client's folder and a program of its name, installs Zalki
// there with the real binary, and returns the binary, the home, the state folder and the environment.
func grokInstalledHome(t *testing.T) (binary, home, state string, env []string) {
	t.Helper()
	binary = checkRealBinary(t)
	home = t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".grok"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "grok"), []byte("#!/bin/sh\necho 'grok 2.0.7'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	state = filepath.Join(home, "state")
	env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "LC_ALL=C"}
	if out, diagnostic, code := runWithEnvironment(t, binary, env, "", "install", "--yes", "--state", state); code != 0 || !strings.Contains(out, ".grok") {
		t.Fatalf("install: exit %d %q %q", code, out, diagnostic)
	}
	return binary, home, state, env
}

// The real binary offers the client where a user reads: doctor (text and JSON) has a section for it and
// the shell completion of --agent lists it.
func TestDoctorAndCompletionKnowGrokBuild(t *testing.T) {
	binary, _, state, env := grokInstalledHome(t)
	if out, _, _ := runWithEnvironment(t, binary, env, "", "doctor", "--json", "--state", state); !json.Valid([]byte(out)) || !strings.Contains(out, "Grok Build") {
		t.Fatalf("doctor --json does not name the client:\n%s", out)
	}
	if text, _, _ := runWithEnvironment(t, binary, env, "", "doctor", "--state", state); !strings.Contains(text, "Grok Build") {
		t.Fatalf("doctor does not name the client:\n%s", text)
	}
	if completion, _, _ := runWithEnvironment(t, binary, env, "", "__complete", "hook", "--agent", ""); !strings.Contains(completion, "grok") {
		t.Errorf("the completion does not list the client:\n%s", completion)
	}
}

// The hook command knows the client: a start of a chat that the client lists as open registers it, and
// list shows it. The process of the chat is a sleeping child of this test.
func TestTheHookCommandRegistersAChatOfGrokBuild(t *testing.T) {
	binary, home, state, env := grokInstalledHome(t)
	sleeper := exec.CommandContext(t.Context(), "/bin/sleep", "60")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() })
	writeGrokFixtureRow(t, filepath.Join(home, ".grok"), "00000000-0000-4000-8000-0000000000a9", sleeper.Process.Pid)
	started := append([]string{"GROK_SESSION_ID=00000000-0000-4000-8000-0000000000a9", "GROK_HOOK_EVENT=session_start"}, env...)
	input := `{"hook_event_name":"SessionStart","session_id":"00000000-0000-4000-8000-0000000000a9","cwd":"/workspace","source":"new"}`
	if _, diagnostic, code := runWithEnvironment(t, binary, started, input, "hook", "--agent", "grok", "--state", state); code != 0 || strings.Contains(diagnostic, "unsupported agent") {
		t.Fatalf("the hook command: exit %d %q", code, diagnostic)
	}
	if out, _, code := runWithEnvironment(t, binary, env, "", "list", "--state", state); code != 0 || !strings.Contains(out, "00000000-0000-4000-8000-0000000000a9") {
		t.Fatalf("list does not show the chat: exit %d %q", code, out)
	}
}

// Another program that runs the Claude Code hooks (Grok Build reads them too) is named in doctor with
// the words for it: a refused call of the Claude hook command is counted, and doctor says why that is expected.
func TestDoctorSaysGrokBuildRunsTheClaudeHooks(t *testing.T) {
	binary := checkRealBinary(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".grok"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "state")
	env := []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, diagnostic, code := runWithEnvironment(t, binary, env, "", "install", "--yes", "--state", state); code != 0 {
		t.Fatalf("install: exit %d %q", code, diagnostic)
	}
	// A call that carries the client's own variables but arrives at the Claude command.
	foreign := append([]string{"GROK_SESSION_ID=00000000-0000-4000-8000-0000000000a9", "GROK_HOOK_EVENT=session_start"}, env...)
	input := `{"hook_event_name":"SessionStart","session_id":"00000000-0000-4000-8000-0000000000a9","cwd":"/workspace","source":"startup"}`
	if _, diagnostic, code := runWithEnvironment(t, binary, foreign, input, "hook", "--agent", "claude", "--state", state); code != 0 {
		t.Fatalf("the Claude hook command refused loudly: exit %d %q", code, diagnostic)
	}
	text, _, _ := runWithEnvironment(t, binary, env, "", "doctor", "--state", state)
	if !strings.Contains(text, "Zalki ignored 1 Claude Code hook call from another program (last: ") || !strings.Contains(text, "This is expected when Grok Build runs those hooks. Zalki uses separate hooks for Grok Build.") {
		t.Fatalf("doctor does not say it:\n%s", text)
	}
}

// grokFixtureStart uses a real JSON microsecond number on macOS, as Grok
// writes it. Other platforms retain the exactly comparable kernel string.
func grokFixtureStart(t *testing.T, pid int) any {
	t.Helper()
	info, err := procwatch.Read(pid)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "darwin" {
		return info.Start
	}
	seconds, micros, ok := strings.Cut(info.Start, ".")
	whole, wholeErr := strconv.ParseUint(seconds, 10, 64)
	fraction, fractionErr := strconv.ParseUint(micros, 10, 64)
	if !ok || len(micros) != 6 || wholeErr != nil || fractionErr != nil {
		t.Fatal("invalid fixture kernel start", info.Start)
	}
	return whole*1000000 + fraction
}

// Add only the explicitly named fixture chat, retaining the other native rows.
func writeGrokFixtureRow(t *testing.T, dir, native string, pid int) {
	t.Helper()
	path := filepath.Join(dir, "active_sessions.json")
	var rows []map[string]json.RawMessage
	raw, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(raw, &rows); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	kept := rows[:0]
	for _, row := range rows {
		var id string
		if err := json.Unmarshal(row["session_id"], &id); err != nil {
			t.Fatal(err)
		}
		if id != native {
			kept = append(kept, row)
		}
	}
	next, err := json.Marshal(map[string]any{"session_id": native, "pid": pid, "pid_start": grokFixtureStart(t, pid), "cwd": "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(next, &row); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(append(kept, row))
	if err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteAtomic(path, raw); err != nil {
		t.Fatal(err)
	}
}
