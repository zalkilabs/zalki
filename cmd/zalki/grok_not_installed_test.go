package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Grok Build has an adapter, but install and upgrade do not set it up yet: its folder is left
// alone and the client is not named anywhere the user reads.
func TestInstallLeavesAGrokBuildFolderAlone(t *testing.T) {
	home := presenceHome(t, ".claude", ".grok")
	state := filepath.Join(home, "state")
	for _, args := range [][]string{{"install", "--state", state, "--yes"}, {"upgrade", "--config-only", "--state", state}} {
		out, diagnostic, err := executeBare(t, home, "", args...)
		if err != nil || strings.Contains(out+diagnostic, "Grok Build") || strings.Contains(out+diagnostic, ".grok") {
			t.Fatalf("%v: the client must not be offered, counted or named: %q %q %v", args, out, diagnostic, err)
		}
	}
	if entries, err := os.ReadDir(filepath.Join(home, ".grok")); err != nil || len(entries) != 0 {
		t.Fatalf("a file was written for the client: %v %v", entries, err)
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

// A client that is not offered is not named anywhere a user reads, also when its program is on the
// PATH and its folder is in the home: doctor (text and JSON), the shell completion of --agent, the
// hook command, install and upgrade. (The test name avoids the client's name: temporary folders carry it.)
func TestDoctorAndListingsKnowOnlyTheClientsThatAreOffered(t *testing.T) {
	binary := checkRealBinary(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".grok", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "grok"), []byte("#!/bin/sh\necho 'grok 2.0.7'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(home, "state")
	env := []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "LC_ALL=C"}
	for _, args := range [][]string{
		{"doctor", "--state", state}, {"doctor", "--json", "--state", state},
		{"__complete", "hook", "--agent", ""}, {"__complete", "send", "--agent", ""},
		{"install", "--yes", "--state", state}, {"upgrade", "--config-only", "--state", state}, {"uninstall", "--yes", "--state", state},
	} {
		out, diagnostic, _ := runWithEnvironment(t, binary, env, "", args...)
		if text := strings.ToLower(out + diagnostic); strings.Contains(text, "grok") || len(out+diagnostic) == 0 {
			t.Errorf("%v names the client that is not offered, or printed nothing:\n%s%s", args, out, diagnostic)
		}
	}
	// A start hook for a made-up chat, with the client's own variables set as its hook runner would set them:
	// the command does not know the client, so it fails, registers nothing, and list shows nothing.
	started := append([]string{"GROK_SESSION_ID=00000000-0000-4000-8000-0000000000a9", "GROK_HOOK_EVENT=session_start"}, env...)
	input := `{"hook_event_name":"SessionStart","session_id":"00000000-0000-4000-8000-0000000000a9","cwd":"/workspace","source":"new"}`
	if out, diagnostic, code := runWithEnvironment(t, binary, started, input, "hook", "--agent", "grok", "--state", state); code == 0 || out != "" || !strings.Contains(diagnostic, "unsupported agent") {
		t.Fatalf("the hook command must not know the client: exit %d %q %q", code, out, diagnostic)
	}
	if out, diagnostic, code := runWithEnvironment(t, binary, env, "", "list", "--state", state); code != 0 || strings.Contains(strings.ToLower(out+diagnostic), "grok") || strings.Contains(out+diagnostic, "00000000-0000-4000-8000-0000000000a9") {
		t.Fatalf("list shows a chat of the client: exit %d %q %q", code, out, diagnostic)
	}
	if entries, _ := os.ReadDir(filepath.Join(state, "sessions")); len(entries) != 0 {
		t.Fatalf("the refused hook call left a session record: %v", entries)
	}
	if entries, err := os.ReadDir(filepath.Join(home, ".grok", "hooks")); err != nil || len(entries) != 0 {
		t.Fatalf("a hook file was written for the client: %v %v", entries, err)
	}
}
