package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBinaryDoctorNamesTheCodexCLIVersionItChecked(t *testing.T) {
	binary := checkRealBinary(t)
	home := codexDiagnosticTestDir(t)
	state := filepath.Join(home, "state")
	addFakeClient(t, home, "codex", "codex-cli 0.174.0")
	env := []string{"HOME=" + home, "PATH=" + filepath.Join(home, "bin"), "LC_ALL=C"}
	install := exec.CommandContext(t.Context(), binary, "--state", state, "install", "--yes")
	install.Env = env
	if output, err := install.CombinedOutput(); err != nil {
		t.Fatalf("install: %v\n%s", err, output)
	}

	output := binaryCodexProblemReport(t, binary, state, env)
	const want = "[problem] Codex: its 8 zalki hooks are not trusted yet (CLI version 0.174.0)\n" +
		"          Next: open /hooks in Codex and trust the zalki hooks, then send a message in each thread\n"
	if !strings.Contains(string(output), want) {
		t.Fatalf("doctor: missing %q\n%s", want, output)
	}

	key := trustInstalledCodexPreToolUse(t, filepath.Join(home, ".codex"))
	checkBinaryCodexPreToolUseTrust(t, binaryCodexProblemReport(t, binary, state, env, "--json"), key)
}

func binaryCodexProblemReport(t *testing.T, binary, state string, env []string, flags ...string) []byte {
	t.Helper()
	doctor := exec.CommandContext(t.Context(), binary, append([]string{"--state", state, "doctor"}, flags...)...)
	doctor.Env = env
	output, err := doctor.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("doctor: want problem exit, got %v\n%s", err, output)
	}
	return output
}

func trustInstalledCodexPreToolUse(t *testing.T, root string) string {
	t.Helper()
	hooksPath := filepath.Join(root, "hooks.json")
	raw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Hooks map[string][]struct {
			Matcher string           `json:"matcher"`
			Hooks   []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	groups := document.Hooks["PreToolUse"]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 {
		t.Fatalf("expected one installed PreToolUse handler, got %+v", groups)
	}
	// The native fingerprint includes the installed command and default async value.
	groups[0].Hooks[0]["async"] = false
	var canonical bytes.Buffer
	encoder := json.NewEncoder(&canonical)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{
		"event_name": "pre_tool_use", "matcher": groups[0].Matcher, "hooks": groups[0].Hooks,
	}); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(bytes.TrimSuffix(canonical.Bytes(), []byte("\n")))
	key := hooksPath + ":pre_tool_use:0:0"
	configPath := filepath.Join(root, "config.toml")
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeCodexFixture(t, configPath, string(config)+fmt.Sprintf("\n[hooks.state.%q]\ntrusted_hash = \"sha256:%x\"\n", key, hash))
	return key
}

func checkBinaryCodexPreToolUseTrust(t *testing.T, output []byte, key string) {
	t.Helper()
	var report struct {
		Codex struct {
			Status string `json:"status"`
			Hooks  []struct {
				Event   string `json:"event"`
				Key     string `json:"key"`
				Status  string `json:"status"`
				Matches bool   `json:"trusted_hash_matches"`
			} `json:"hooks"`
		} `json:"codex_hooks"`
	}
	if err := json.Unmarshal(output, &report); err != nil || report.Codex.Status != "compared" || len(report.Codex.Hooks) != 8 {
		t.Fatalf("doctor: expected eight compared Codex hooks: %v\n%s", err, output)
	}
	for _, hook := range report.Codex.Hooks {
		if hook.Event == "PreToolUse" && hook.Key == key && hook.Status == "trusted" && hook.Matches {
			return
		}
	}
	t.Fatalf("doctor: the installed PreToolUse hook is not reported trusted\n%s", output)
}
