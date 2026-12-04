package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// grokEvent runs one hook of a chat of the client through the real bus and returns what the hook wrote.
func grokEvent(t *testing.T, store bus.Store, chat, event string, fields map[string]any) string {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", chat)
	t.Setenv("GROK_HOOK_EVENT", strings.ToLower(event))
	input := map[string]any{"hook_event_name": event, "session_id": chat, "cwd": "/workspace"}
	for key, value := range fields {
		input[key] = value
	}
	raw, _ := json.Marshal(input)
	var out bytes.Buffer
	if err := (&bus.Service{Store: store}).Hook(t.Context(), "grok", bytes.NewReader(raw), &out); err != nil {
		t.Fatalf("%s: %v", event, err)
	}
	return out.String()
}

var keyInText = regexp.MustCompile(`(?:its private key|your private capability) is ([0-9a-f-]{72})`)

// The whole way of the key: a chat that started has no key; a message for it arrives with its key at its next
// tool call, and the key works; a call of the connect tool gives a repair only after the typed command.
func TestAChatGetsItsKeyWithItsFirstMessageAndAnswersAtOnce(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	grokHome(t, grokChat, other)
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	grokEvent(t, store, other, "SessionStart", map[string]any{"source": "new"})
	peer, peerKey, err := store.Register("grok", "22222222-3333-4444-8555-666666666666", "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := "grok:" + grokChat
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: peer.ID, Capability: peerKey, To: chat, MessageID: model.NewUUID(), Body: "hello chat"}); err != nil {
		t.Fatal(err)
	}
	// A tool call of the other chat (no message for it) gives nothing and takes nothing.
	if out := grokEvent(t, store, other, "PostToolUse", map[string]any{"tool_name": "run_terminal_command"}); out != "" {
		t.Fatalf("a chat with no message got text: %q", out)
	}
	out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "run_terminal_command"})
	found := keyInText.FindStringSubmatch(out)
	if found == nil || !strings.Contains(out, "hello chat") || strings.Contains(out, "grok-listen") {
		t.Fatalf("the first text must hold the key and the message and no command: %q", out)
	}
	// The key from the hook works: the chat answers its peer at once.
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: chat, Capability: found[1], To: peer.ID, MessageID: model.NewUUID(), Body: "hello peer"}); err != nil {
		t.Fatalf("the key from the hook does not work: %v", err)
	}
	// A second tool call gives no new key, and a hook call with the public id cannot claim it again.
	if out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__list_agents"}); keyInText.MatchString(out) {
		t.Fatalf("a chat that has its key got a key again: %q", out)
	}
}

func TestTheConnectToolRepairsOnlyAfterTheTypedCommand(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	peer, _, err := store.Register("grok", "22222222-3333-4444-8555-666666666666", "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := "grok:" + grokChat
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	first := keyInText.FindStringSubmatch(grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"}))
	if first == nil {
		t.Fatal("the first connect call gave no key")
	}
	// The model calls connect again on its own: refused, no key.
	if out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"}); keyInText.MatchString(out) || !strings.Contains(out, "This chat's Zalki identity has already been claimed. Ask the user to type /zalki-connect in this chat.") {
		t.Fatalf("a connect call without the user's command must be refused: %q", out)
	}
	// A spoofed prompt hook that is not the command gives no permit.
	grokEvent(t, store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "hello"})
	if out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"}); keyInText.MatchString(out) {
		t.Fatalf("an ordinary prompt gave a permit: %q", out)
	}
	// The typed command: the next connect call repairs, the old key is void, the new key works.
	grokEvent(t, store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
	repaired := keyInText.FindStringSubmatch(grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"}))
	if repaired == nil || repaired[1] == first[1] {
		t.Fatalf("the repair gave no new key: %v", repaired)
	}
	send := func(key string) error {
		_, err := service.Send(context.Background(), bus.SendRequest{Actor: chat, Capability: key, To: peer.ID, MessageID: model.NewUUID(), Body: "x"})
		return err
	}
	if send(first[1]) == nil {
		t.Fatal("the old key still works after a repair")
	}
	if err := send(repaired[1]); err != nil {
		t.Fatalf("the new key does not work: %v", err)
	}
	// The permit was used once.
	if out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"}); keyInText.MatchString(out) {
		t.Fatalf("a used permit worked again: %q", out)
	}
}
