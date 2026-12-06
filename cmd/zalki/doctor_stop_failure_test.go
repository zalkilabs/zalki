package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// writeSettingsWithoutStopFailure makes the Claude settings file the one an
// installation from before the StopFailure hook has.
func writeSettingsWithoutStopFailure(t *testing.T, settings string) {
	t.Helper()
	raw, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	hooks := file["hooks"].(map[string]any)
	if _, ok := hooks["StopFailure"]; !ok {
		t.Fatalf("a new installation has no StopFailure hook: %s", raw)
	}
	delete(hooks, "StopFailure")
	old, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, old, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An installation from before the StopFailure hook has a Claude settings file
// without it. The doctor calls that an old file that needs zalki upgrade, not a
// file that cannot be used; the upgrade adds the hook, keeps the other hooks and
// the doctor is quiet again.
func TestDoctorSaysUpgradeForAClaudeSettingsFileWithoutStopFailure(t *testing.T) {
	home, state := doctorSettingsFixture(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	writeSettingsWithoutStopFailure(t, settings)
	out, err := doctorWords(t, home, state)
	if !errors.Is(err, errReported) || !strings.Contains(out, "[problem] Claude: 1 settings file is out of date") || !strings.Contains(out, "Next: run zalki upgrade") || strings.Contains(out, "cannot be used") {
		t.Fatalf("an old settings file: %v\n%s", err, out)
	}
	if _, _, err := executeBare(t, home, "", "upgrade", "--config-only", "--state", state); err != nil {
		t.Fatal(err)
	}
	upgraded, err := os.ReadFile(settings)
	if err != nil || !strings.Contains(string(upgraded), `"StopFailure"`) || !strings.Contains(string(upgraded), `"UserPromptSubmit"`) {
		t.Fatalf("the upgrade did not add the hook and keep the others: %v\n%s", err, upgraded)
	}
	if out, err := doctorWords(t, home, state); err != nil || !strings.Contains(out, "[ok]      Claude: Zalki settings are in place") {
		t.Fatalf("after the upgrade: %v\n%s", err, out)
	}
}

// The program the client starts, given the payload Claude Code 2.1.333 sends when
// a turn ends with an API error (recorded in a live run): a busy chat is ready.
func TestStopFailureHookActualCLI(t *testing.T) {
	binary := checkRealBinary(t)
	store, _ := pluginOwnerFixture(t)
	const native = "00000000-0000-4000-8000-000000000194"
	target, _, err := store.Register("claude", native, t.TempDir(), &model.Endpoint{Path: "/fixture/not-a-real-socket"})
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Update(target.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	payload := `{"session_id":"` + native + `","transcript_path":"/fixture/t.jsonl","cwd":"/fixture/workspace","prompt_id":"p-1","effort":{"level":"high"},"hook_event_name":"StopFailure","error":"model_not_found","last_assistant_message":"There is an issue with the selected model."}`
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--state", store.Dir(), "--log-level", "off", "hook", "--agent", "claude")
	// A real Claude Code call has an identity variable in its environment.
	cmd.Env = append(os.Environ(), "CLAUDECODE=1")
	cmd.Stdin = strings.NewReader(payload)
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	if err := cmd.Run(); err != nil || out.Len() != 0 || diagnostic.Len() != 0 {
		t.Fatalf("hook exit: %v stdout=%q stderr=%q", err, out.String(), diagnostic.String())
	}
	sessions, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range sessions {
		if session.ID == target.ID {
			if session.State != model.StateReady {
				t.Fatalf("a StopFailure left the chat %s, want ready", session.State)
			}
			return
		}
	}
	t.Fatal("target missing after hook")
}
