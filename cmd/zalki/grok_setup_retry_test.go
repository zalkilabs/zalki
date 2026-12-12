package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The native client blocks the first dispatch, then asks the user before the
// unchanged request reaches the real MCP server. The hook must not spend it.
func TestGrokApprovedListenRetryAfterNativeBlock(t *testing.T) {
	for _, laterTurn := range []bool{false, true} {
		name := "same turn"
		if laterTurn {
			name = "later turn"
		}
		t.Run(name, func(t *testing.T) { checkApprovedGrokRetry(t, laterTurn) })
	}
}

func checkApprovedGrokRetry(t *testing.T, laterTurn bool) {
	t.Helper()
	w := newNormalDayWorld(t)
	target := w.chat("approval-retry", os.Getpid(), "")
	own := w.client(target)
	if offer := w.hook(target, "PostToolUse", "read_file", nil); !strings.Contains(offer, "`listen`") {
		t.Fatal("first ordinary tool did not offer setup")
	}
	if result := normalDayCall(t, own, "list_agents", map[string]any{}); result.IsError {
		t.Fatal("anonymous first lookup did not execute successfully")
	}
	key := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	args := map[string]any{"actor": target.actor(), "capability": key}
	before := grokSetupCycle(t, w, target)
	identity := grokSetupIdentity(t, w, target)
	// No Listen reaches the server at the initial client-side auto-review block.
	if out := w.hook(target, "PostToolUseFailure", "zalki__listen", nil); out != "" {
		t.Fatal("blocked setup emitted credentials, a command, or inbox context")
	}
	if after := grokSetupCycle(t, w, target); !bytes.Equal(before, after) {
		t.Error("client-side block consumed or changed the unused setup offer")
	}
	if !bytes.Equal(identity, grokSetupIdentity(t, w, target)) {
		t.Fatal("blocked Listen changed the chat identity")
	}
	if result := normalDayCall(t, own, "list_messages", args); result.IsError {
		t.Fatal("intermediate inbox lookup failed")
	}
	if out := w.hook(target, "PostToolUse", "zalki__list_messages", nil); out != "" {
		t.Fatal("intermediate inbox lookup repeated setup")
	}
	if laterTurn {
		w.hook(target, "Stop", "", nil)
		w.hook(target, "UserPromptSubmit", "", nil)
		if out := w.hook(target, "PostToolUse", "read_file", nil); out != "" {
			t.Fatal("another turn repeated the setup offer")
		}
	}
	code := grokApprovedCode(t, own, args)
	if again := normalDayCall(t, own, "listen", args); !again.IsError {
		t.Fatal("approved retry issued a second code")
	}
	if out := w.hook(target, "PostToolUse", "zalki__listen", nil); out != "" {
		t.Fatal("successful Listen mixed inbox context with its command")
	}
	done, notice := w.helper(target, code)
	w.hook(target, "Stop", "", nil)
	sender := w.chat("retry-sender", normalDayOwner(t), "")
	senderKey := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	msg := normalDaySend(t, w.client(sender), sender, senderKey, target.actor(), "after approved retry")
	normalDayWake(t, done, notice)
	if body := w.hook(target, "PostToolUse", "read_file", nil); strings.Count(body, "[zalki message "+msg.ID+"]") != 1 {
		t.Fatal("approved setup did not preserve the next-hook body")
	}
}

func grokApprovedCode(t *testing.T, own *mcp.ClientSession, args map[string]any) string {
	t.Helper()
	result := normalDayCall(t, own, "listen", args)
	if result.IsError {
		t.Fatal("user-approved unchanged Listen retry lost its setup offer")
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return normalDayCode(t, string(raw))
}

func grokSetupCycle(t *testing.T, w normalDayWorld, target normalDayChat) []byte {
	t.Helper()
	digest := sha256.Sum256([]byte(target.actor()))
	raw, err := os.ReadFile(filepath.Join(w.state, "listener-cycles", hex.EncodeToString(digest[:])+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGrokBlockedFirstLookupDoesNotClaimOrSpendSetup(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("lookup-retry", os.Getpid(), "")
	own := w.client(target)
	w.hook(target, "PostToolUse", "read_file", nil)
	before := grokSetupCycle(t, w, target)
	identity := grokSetupIdentity(t, w, target)
	if out := w.hook(target, "PostToolUseFailure", "zalki__list_agents", nil); out != "" {
		t.Fatal("blocked first lookup issued credentials or context")
	}
	if !bytes.Equal(before, grokSetupCycle(t, w, target)) {
		t.Error("blocked first lookup spent the unused offer")
	}
	if !bytes.Equal(identity, grokSetupIdentity(t, w, target)) {
		t.Fatal("blocked first lookup claimed the identity")
	}
	if result := normalDayCall(t, own, "list_agents", map[string]any{}); result.IsError {
		t.Fatal("approved anonymous lookup did not execute successfully")
	}
	key := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	if out := w.hook(target, "PostToolUse", "zalki__list_agents", nil); out != "" {
		t.Fatal("repeated lookup claimed another key or repeated setup")
	}
	grokApprovedCode(t, own, map[string]any{"actor": target.actor(), "capability": key})
}

func grokSetupIdentity(t *testing.T, w normalDayWorld, target normalDayChat) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(w.state, "sessions", "grok_"+target.native+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity struct {
		KeyHash string          `json:"key_hash"`
		State   json.RawMessage `json:"adapter_state"`
	}
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// Declining in the native client never authorizes a server call. The failed
// hook and cancelled turn must remain quiet without taking the queued body.
func TestGrokDeclinedSetupDoesNotRepeatAndDeliversAtNextTool(t *testing.T) {
	for _, tool := range []string{"zalki__list_agents", "zalki__listen"} {
		for _, end := range []string{"Stop", "StopCancelled"} {
			t.Run(tool+"/"+end, func(t *testing.T) { checkGrokDeclinedSetup(t, tool, end) })
		}
	}
}

func checkGrokDeclinedSetup(t *testing.T, tool, end string) {
	t.Helper()
	w := newNormalDayWorld(t)
	target := w.chat("declined-setup", os.Getpid(), "")
	sender := w.chat("decline-sender", normalDayOwner(t), "")
	senderKey := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	w.hook(target, "PostToolUse", "read_file", nil)
	if tool == "zalki__listen" {
		if result := normalDayCall(t, w.client(target), "list_agents", map[string]any{}); result.IsError {
			t.Fatal("anonymous lookup failed before the declined Listen")
		}
		normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	}
	msg := normalDaySend(t, w.client(sender), sender, senderKey, target.actor(), "waiting after user refusal")
	before := grokSetupCycle(t, w, target)
	if out := w.hook(target, "PostToolUseFailure", tool, nil); out != "" {
		t.Fatal("declined setup produced context or took the pending message")
	}
	w.hook(target, end, "", map[string]any{"reason": "permission_rejected"})
	w.hook(target, "UserPromptSubmit", "", nil)
	text := w.hook(target, "PostToolUse", "read_file", nil)
	if strings.Count(text, "[zalki message "+msg.ID+"]") != 1 || strings.Contains(text, "`listen`") || strings.Contains(text, "grok-listen ") {
		t.Fatal("next ordinary tool did not deliver the body without another setup request")
	}
	if out := w.hook(target, "PostToolUse", "read_file", nil); out != "" {
		t.Fatal("ordinary use repeated the body or the declined setup")
	}
	if !bytes.Equal(before, grokSetupCycle(t, w, target)) {
		t.Fatal("declined setup made a code, helper, or another offer")
	}
}
