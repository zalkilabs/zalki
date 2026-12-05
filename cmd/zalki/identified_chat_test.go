package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// A chat whose client identifies its calls has no capability: the commands that
// need one say so and name the step to take.
func TestCommandsRefuseAChatThatIsIdentifiedByItsClient(t *testing.T) {
	store, codex := pluginOwnerFixture(t)
	t.Setenv("ZALKI_CAPABILITY", "any-value")
	t.Setenv("ZALKI_ACTOR", codex.ID)
	for _, action := range []string{"mute", "unmute"} {
		raw, err := pluginOwnerLocal(t, store.Dir(), action, "external")
		want := "ask the owner to run zalki plugins " + action + " NAME for you"
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(string(raw), "Muted") {
			t.Fatalf("plugin %s for a Codex chat: %v %q", action, err, raw)
		}
	}
	home := configTestHome(t)
	input, err := json.Marshal(map[string]string{"actor": codex.ID, "to": codex.ID, "body": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := execute(t, home, string(input), "--state", filepath.Join(home, "state"), "send")
	if err == nil || !strings.Contains(err.Error(), "use the Zalki tool send_message inside the chat") || out != "" {
		t.Fatalf("send for a Codex chat: %v %q", err, out)
	}
}

func TestCommandsStillWorkForAChatWithACapability(t *testing.T) {
	store, _ := pluginOwnerFixture(t)
	session, key, err := store.Register("cursor", "00000000-0000-4000-8000-0000000000f1", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZALKI_ACTOR", session.ID)
	t.Setenv("ZALKI_CAPABILITY", key)
	if raw, err := pluginOwnerLocal(t, store.Dir(), "mute", "external"); err != nil || string(raw) != "Muted external for this session.\n" {
		t.Fatalf("plugin mute for a Cursor chat: %v %q", err, raw)
	}
	if model.ValidateSessionAddress(session.ID) != nil {
		t.Fatal("test setup")
	}
}
