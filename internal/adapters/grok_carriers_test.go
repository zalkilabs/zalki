package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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
	// These are independent open chats; a shared PID would intentionally hold
	// the older registration until its own authenticated use.
	writeGrokFixtureRow(t, os.Getenv("GROK_HOME"), other, os.Getppid())
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	grokEvent(t, store, other, "SessionStart", map[string]any{"source": "new"})
	peer, peerKey, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	chat := "grok:" + grokChat
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: peer.ID, Capability: peerKey, To: chat, MessageID: model.NewUUID(), Body: "hello chat"}); err != nil {
		t.Fatal(err)
	}
	// The other chat gets only its own setup offer. The message stays queued for its recipient.
	if out := grokEvent(t, store, other, "PostToolUse", map[string]any{"tool_name": "run_terminal_command"}); !strings.Contains(out, "`listen`") || keyInText.MatchString(out) || strings.Contains(out, "hello chat") {
		t.Fatal("the other chat did not get a body-free setup offer")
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
	peer, _, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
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

// failedReply reads the reply to the hook of a failed tool call, which must name that event.
func failedReply(t *testing.T, out string) string {
	t.Helper()
	var reply struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.Output.Event != "PostToolUseFailure" {
		t.Fatalf("not the reply the client reads after a failed call: %q %v", out, err)
	}
	return reply.Output.Context
}

// A resumed chat still has its old key in its transcript. The call it makes with that key is refused and
// the client runs only the hook for failed calls: it must bring the new key and the waiting message.
func TestAResumedChatRecoversAtItsRefusedCall(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	peer, peerKey, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	chat := "grok:" + grokChat
	tool := map[string]any{"tool_name": "zalki__list_messages"}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	old := keyInText.FindStringSubmatch(grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__list_agents"}))
	if old == nil {
		t.Fatal("the chat got no key")
	}
	grokEvent(t, store, grokChat, "SessionEnd", nil)
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "load"})
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: peer.ID, Capability: peerKey, To: chat, MessageID: model.NewUUID(), Body: "after the resume"}); err != nil {
		t.Fatal(err)
	}
	reply := func(key string) error {
		_, err := service.Send(context.Background(), bus.SendRequest{Actor: chat, Capability: key, To: peer.ID, MessageID: model.NewUUID(), Body: "x"})
		return err
	}
	if reply(old[1]) == nil {
		t.Fatal("the key from before the resume still works")
	}
	text := failedReply(t, grokEvent(t, store, grokChat, "PostToolUseFailure", tool))
	fresh := keyInText.FindStringSubmatch(text)
	if fresh == nil || fresh[1] == old[1] || strings.Count(text, "after the resume") != 1 || strings.Contains(text, "grok-listen") {
		t.Fatalf("the failed call must bring a new key and the message, and no command: %q", text)
	}
	if err := reply(fresh[1]); err != nil {
		t.Fatalf("the new key does not work: %v", err)
	}
	for _, event := range []string{"PostToolUseFailure", "PostToolUse"} {
		if out := grokEvent(t, store, grokChat, event, tool); out != "" {
			t.Fatalf("%s gave the key or the message a second time: %q", event, out)
		}
	}
}

// A failed call claims nothing for a chat that has its key, and counts nothing against it. A message that
// is waiting arrives after the failed call of a Zalki tool.
func TestAFailedZalkiCallOfAChatWithItsKeyDeliversAndClaimsNothing(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	peer, peerKey, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__list_agents"})
	before := adapterTestSession(t, store, "grok:"+grokChat)
	if out := grokEvent(t, store, grokChat, "PostToolUseFailure", map[string]any{"tool_name": "zalki__send_message"}); out != "" {
		t.Fatalf("a chat with its key and no message got text: %q", out)
	}
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: peer.ID, Capability: peerKey, To: before.ID, MessageID: model.NewUUID(), Body: "still here"}); err != nil {
		t.Fatal(err)
	}
	text := failedReply(t, grokEvent(t, store, grokChat, "PostToolUseFailure", map[string]any{"tool_name": "zalki__send_message"}))
	if !strings.Contains(text, "still here") || keyInText.MatchString(text) {
		t.Fatalf("message only: %q", text)
	}
	after := adapterTestSession(t, store, before.ID)
	if after.KeyHash != before.KeyHash || string(after.AdapterState) != string(before.AdapterState) {
		t.Fatalf("a failed call changed the identity: %s -> %s", before.AdapterState, after.AdapterState)
	}
}

// The failure of a tool that is not Zalki's, an interrupted one too, takes no message and claims no key:
// the message stays queued and arrives at the next tool call that succeeds.
func TestTheFailureOfAnotherToolLeavesTheMessageWaiting(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	service := &bus.Service{Store: store}
	peer, peerKey, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	before := adapterTestSession(t, store, "grok:"+grokChat)
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: peer.ID, Capability: peerKey, To: before.ID, MessageID: model.NewUUID(), Body: "not lost"}); err != nil {
		t.Fatal(err)
	}
	for _, fields := range []map[string]any{
		{"tool_name": "run_terminal_command", "is_interrupt": true, "error": "interrupted"},
		{"tool_name": "other__tool", "error": "failed"},
	} {
		if out := grokEvent(t, store, grokChat, "PostToolUseFailure", fields); out != "" {
			t.Fatalf("%v: the failure of another tool got text: %q", fields["tool_name"], out)
		}
	}
	after := adapterTestSession(t, store, before.ID)
	if after.KeyHash != before.KeyHash || string(after.AdapterState) != string(before.AdapterState) || after.State != before.State {
		t.Fatalf("the failure of another tool changed the chat: %+v -> %+v", before, after)
	}
	out := grokEvent(t, store, grokChat, "PostToolUse", map[string]any{"tool_name": "run_terminal_command"})
	if strings.Count(out, "not lost") != 1 || !keyInText.MatchString(out) {
		t.Fatalf("the next call that succeeds must bring the message and the key: %q", out)
	}
}

// A new chat may call a tool that needs a key before it has one. The call is refused, and the hook of the
// failed call brings the key.
func TestANewChatWhoseFirstCallIsRefusedGetsItsKey(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	peer, _, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	found := keyInText.FindStringSubmatch(failedReply(t, grokEvent(t, store, grokChat, "PostToolUseFailure", map[string]any{"tool_name": "zalki__send_message"})))
	if found == nil {
		t.Fatal("the refused first call brought no key")
	}
	if _, err := (&bus.Service{Store: store}).Send(context.Background(), bus.SendRequest{Actor: "grok:" + grokChat, Capability: found[1], To: peer.ID, MessageID: model.NewUUID(), Body: "first"}); err != nil {
		t.Fatalf("the key does not work: %v", err)
	}
}

// The answer to a failed connect call names the event of a failed call too.
func TestAFailedConnectCallIsAnsweredUnderItsOwnEvent(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	grokEvent(t, store, grokChat, "SessionStart", map[string]any{"source": "new"})
	if text := failedReply(t, grokEvent(t, store, grokChat, "PostToolUseFailure", map[string]any{"tool_name": "zalki__connect"})); !keyInText.MatchString(text) {
		t.Fatalf("no key: %q", text)
	}
}
