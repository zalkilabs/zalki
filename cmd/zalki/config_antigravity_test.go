package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/model"
)

// The idle wake setting reaches the Antigravity adapter: on, a chat may take a
// listener; off, it may not.
func TestIdleWakeSettingReachesTheAntigravityAdapter(t *testing.T) {
	for _, on := range []bool{true, false} {
		registry := newCommandOptions(t.TempDir()).registryFactory(config.Snapshot{Settings: config.Settings{AntigravityIdleWake: config.Value[bool]{Value: on}}})
		adapter, err := registry.Lookup("antigravity")
		if err != nil {
			t.Fatal(err)
		}
		if got := adapter.ReceiveCapabilities(model.Session{}).RequiresListener; got != on {
			t.Fatalf("idle wake %t gave RequiresListener %t", on, got)
		}
	}
}

func TestConfigUnsetShowsTheIdleWakeDefault(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "selected.json")
	if _, _, err := execute(t, home, "", "--config", path, "config", "set", "antigravity.idle_wake", "false"); err != nil {
		t.Fatal(err)
	}
	out, diagnostic, err := execute(t, home, "", "--config", path, "config", "unset", "antigravity.idle_wake")
	want := "Done: antigravity.idle_wake is back to its default, true.\nNext: restart or reconnect running clients so they use it.\n"
	if err != nil || diagnostic != "" || out != want {
		t.Fatalf("unset result: %q %q %v", out, diagnostic, err)
	}
}

func TestConfigSetsAndUnsetsTheHelperStartWait(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "selected.json")
	out, diagnostic, err := execute(t, home, "", "--config", path, "config", "set", "antigravity.helper_start_wait", "45s")
	if err != nil || diagnostic != "" || !strings.Contains(out, "antigravity.helper_start_wait") || !strings.Contains(out, "45s") {
		t.Fatalf("set result: %q %q %v", out, diagnostic, err)
	}
	if _, _, err := execute(t, home, "", "--config", path, "config", "set", "antigravity.helper_start_wait", "0s"); err == nil {
		t.Fatal("a wait of 0s was accepted")
	}
	out, diagnostic, err = execute(t, home, "", "--config", path, "config", "unset", "antigravity.helper_start_wait")
	want := "Done: antigravity.helper_start_wait is back to its default, 20s.\nNext: restart or reconnect running clients so they use it.\n"
	if err != nil || diagnostic != "" || out != want {
		t.Fatalf("unset result: %q %q %v", out, diagnostic, err)
	}
}
