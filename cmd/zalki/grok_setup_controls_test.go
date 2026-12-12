package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestGrokStaleLookupBeforeAnyOfferStillGetsKeyAndBody(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("stale-lookup", os.Getpid(), "")
	old := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	w.hook(target, "SessionEnd", "", nil)
	w.hook(target, "SessionStart", "", map[string]any{"source": "load", "session_title": target.name})
	sender := w.chat("stale-sender", normalDayOwner(t), "")
	senderKey := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	msg := normalDaySend(t, w.client(sender), sender, senderKey, target.actor(), "waiting on resumed chat")
	own := w.client(target)
	args := map[string]any{"actor": target.actor(), "capability": old}
	if result := normalDayCall(t, own, "list_agents", args); !result.IsError {
		t.Fatal("stale-key lookup unexpectedly authenticated")
	}
	out := w.hook(target, "PostToolUseFailure", "zalki__list_agents", nil)
	key := normalDayKey(t, out)
	if key == old || strings.Count(out, "[zalki message "+msg.ID+"]") != 1 || strings.Contains(out, "grok-listen ") {
		t.Fatal("failed lookup outside setup did not carry the fresh key and exact body")
	}
	if out := w.hook(target, "PostToolUse", "read_file", nil); strings.Contains(out, msg.ID) || strings.Contains(out, key) {
		t.Fatal("ordinary use repeated the resumed identity or body")
	}
	if result := normalDayCall(t, own, "list_agents", map[string]any{"actor": target.actor(), "capability": key}); result.IsError {
		t.Fatal("the first-key carrier did not provide a working key")
	}
}

func TestGrokApprovedListenContendersIssueOneCode(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("contending-listen", os.Getpid(), "")
	w.hook(target, "PostToolUse", "read_file", nil)
	key := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	w.hook(target, "PostToolUseFailure", "zalki__listen", nil)
	own := w.client(target)
	args := map[string]any{"actor": target.actor(), "capability": key}
	type answer struct {
		result *mcp.CallToolResult
		err    error
	}
	results := make(chan answer, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			result, err := own.CallTool(t.Context(), &mcp.CallToolParams{Name: "listen", Arguments: args})
			results <- answer{result, err}
		}()
	}
	close(start)
	issued, refused := 0, 0
	for range 2 {
		a := <-results
		if a.err != nil {
			t.Fatal("contending Listen transport failed", a.err)
		}
		if a.result.IsError {
			refused++
		} else {
			raw, err := json.Marshal(a.result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			normalDayCode(t, string(raw))
			issued++
		}
	}
	if issued != 1 || refused != 1 {
		t.Fatal("contending authenticated retries did not issue exactly one code")
	}
}

func TestGrokBlockedSetupPreservesQueuedNativeOrderAndOneReply(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("queued-retry", os.Getpid(), "")
	sender := w.chat("queued-sender", normalDayOwner(t), "")
	senderKey := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	w.hook(target, "PostToolUse", "read_file", nil)
	key := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	msg := normalDaySend(t, w.client(sender), sender, senderKey, target.actor(), "queued before setup review")
	before := grokQueuedRecord(t, w, msg.ID)
	if out := w.hook(target, "PostToolUseFailure", "zalki__listen", nil); out != "" || !bytes.Equal(before, grokQueuedRecord(t, w, msg.ID)) {
		t.Fatal("blocked setup consumed the queued message")
	}
	own := w.client(target)
	args := map[string]any{"actor": target.actor(), "capability": key}
	result := normalDayCall(t, own, "list_messages", args)
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil || result.IsError || !bytes.Contains(raw, []byte(msg.ID)) {
		t.Fatal("native-order inbox lookup lost the exact queued ID", err)
	}
	// The read and its hook can display the same unacknowledged ID. That is
	// separate from settling the parent or committing a second linked reply.
	if out := w.hook(target, "PostToolUse", "zalki__list_messages", nil); strings.Count(out, "[zalki message "+msg.ID+"]") != 1 {
		t.Fatal("the next eligible hook lost the exact queued ID")
	}
	before = grokQueuedRecord(t, w, msg.ID)
	secondMessage := normalDaySend(t, w.client(sender), sender, senderKey, target.actor(), "queued immediately before approved Listen")
	secondBefore := grokQueuedRecord(t, w, secondMessage.ID)
	grokApprovedCode(t, own, args)
	if out := w.hook(target, "PostToolUse", "zalki__listen", nil); out != "" || !bytes.Equal(before, grokQueuedRecord(t, w, msg.ID)) || !bytes.Equal(secondBefore, grokQueuedRecord(t, w, secondMessage.ID)) {
		t.Fatal("successful setup mixed a body with its command or settled the parent")
	}
	if out := w.hook(target, "PostToolUse", "read_file", nil); strings.Count(out, "[zalki message "+secondMessage.ID+"]") != 1 || strings.Contains(out, msg.ID) {
		t.Fatal("the next eligible hook lost the second queued ID or repeated the first")
	}
	if out := w.hook(target, "PostToolUse", "read_file", nil); out != "" {
		t.Fatal("the second queued body repeated")
	}
	reply := map[string]any{"actor": target.actor(), "capability": key, "message_id": msg.ID, "body": "one reply"}
	first := normalDayReceipt(t, normalDayCall(t, own, "reply_message", reply))
	second := normalDayReceipt(t, normalDayCall(t, own, "reply_message", reply))
	if first.ID != second.ID {
		t.Fatal("identical reply retry committed a second reply")
	}
	grokOneLinkedReply(t, w, msg.ID)
}

func grokQueuedRecord(t *testing.T, w normalDayWorld, id string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(w.state, "messages", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var msg model.Message
	if err := json.Unmarshal(raw, &msg); err != nil || msg.ID != id || msg.AcknowledgedAt != "" {
		t.Fatal("queued parent is missing or unexpectedly acknowledged", err)
	}
	return raw
}

func grokOneLinkedReply(t *testing.T, w normalDayWorld, parent string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.state, "messages"))
	if err != nil {
		t.Fatal(err)
	}
	linked := 0
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(w.state, "messages", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var msg model.Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.ReplyTo == parent {
			linked++
		}
	}
	if linked != 1 {
		t.Fatal("the exact parent did not get one linked reply")
	}
}
