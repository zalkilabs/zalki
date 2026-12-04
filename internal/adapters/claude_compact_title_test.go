package adapters_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
)

// A compaction keeps a Claude chat (its generation) but still takes the new title of the start as the
// chat's name: only a client that keeps a chat as it is, with its name, may skip the title, and none of
// the clients of today does.
func TestAClaudeCompactionWithANewTitleRenamesTheChat(t *testing.T) {
	store, _, _ := codexEndFixture(t, false)
	target, _ := registerAdapterSession(t, store, "claude")
	claudeEnvironment(t, target)
	service := &bus.Service{Store: store}
	start := func(title string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"session_id": target.NativeID, "hook_event_name": "SessionStart", "source": "compact", "cwd": target.CWD, "session_title": title})
		if err := service.Hook(t.Context(), "claude", hookReader("claude", raw), &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	before := adapterTestSession(t, store, target.ID)
	start("first title")
	first := adapterTestSession(t, store, target.ID)
	start("second title")
	second := adapterTestSession(t, store, target.ID)
	if first.Name != "first title" || second.Name != "second title" {
		t.Fatalf("a compaction start must rename the chat: %q then %q", first.Name, second.Name)
	}
	if first.Generation != before.Generation || second.Generation != before.Generation {
		t.Fatal("a compaction keeps the generation of the chat")
	}
}
