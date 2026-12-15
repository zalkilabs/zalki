package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func claudePreToolUse(t *testing.T, service *bus.Service, native, toolUseID string) (string, error) {
	t.Helper()
	input, err := json.Marshal(agent.HookInput{SessionID: native, Event: "PreToolUse", ToolUseID: toolUseID, ToolName: "mcp__zalki__send_message"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = service.Hook(t.Context(), "claude", hookReader("claude", input), &out)
	return out.String(), err
}

func TestAClaudePreToolUseHookRecordsTheCallForItsChat(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "claude")
	service := bus.Service{Store: store}
	native := strings.TrimPrefix(session.ID, "claude:")
	before := adapterTestSession(t, store, session.ID)
	if out, err := claudePreToolUse(t, &service, native, "toolu_abc123"); err != nil || out != "" {
		t.Fatalf("the hook must succeed and print nothing: %q %v", out, err)
	}
	after := adapterTestSession(t, store, session.ID)
	if after.State != before.State || after.UpdatedAt != before.UpdatedAt || after.Generation != before.Generation {
		t.Fatalf("a PreToolUse hook changed the session: %+v -> %+v", before, after)
	}
	grant, attested, err := attestAdapterCall(store, map[string]any{"claudecode/toolUseId": "toolu_abc123"})
	if err != nil || !attested || grant.Actor != session.ID {
		t.Fatalf("grant %+v attested %v err %v", grant, attested, err)
	}
	grant.Release()
	if _, _, err := attestAdapterCall(store, map[string]any{"claudecode/toolUseId": "toolu_abc123"}); err == nil {
		t.Fatal("the record of a Claude call was read twice")
	}
}

func TestAClaudePreToolUseHookOfAnUnknownChatLeavesNothing(t *testing.T) {
	store := adapterTestStore(t)
	service := bus.Service{Store: store}
	if _, err := claudePreToolUse(t, &service, "00000000-0000-4000-8000-0000000000aa", "toolu_1"); err != nil {
		t.Fatalf("an unknown chat must not fail the client: %v", err)
	}
	if n := callRecords(t, store); n != 0 {
		t.Fatalf("%d records for an unknown chat", n)
	}
}

func TestAClaudeCallWithoutAHookRecordSaysWhatToDo(t *testing.T) {
	store := adapterTestStore(t)
	_, attested, err := attestAdapterCall(store, map[string]any{"claudecode/toolUseId": "toolu_none"})
	if !attested || err == nil || !strings.Contains(err.Error(), "restart this session") || strings.Contains(err.Error(), "toolu_none") {
		t.Fatalf("attested %v err %v", attested, err)
	}
}

// Claude Code and Codex run the hook before a prompt that the user may answer
// slowly: their records live much longer than the default two minutes.
func TestClientsThatPromptAfterTheHookKeepTheirRecordsLonger(t *testing.T) {
	for _, kind := range []string{"claude", "codex"} {
		store := adapterTestStore(t)
		session, _ := registerAdapterSession(t, store, kind)
		service := bus.Service{Store: store}
		input, _ := json.Marshal(agent.HookInput{SessionID: strings.TrimPrefix(session.ID, kind+":"), Event: "PreToolUse", ToolUseID: "call_slow", ToolName: "mcp__zalki__send_message"})
		var out bytes.Buffer
		if err := service.Hook(t.Context(), kind, hookReader(kind, input), &out); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		entries, err := os.ReadDir(filepath.Join(store.Dir(), "calls"))
		if err != nil || len(entries) != 1 {
			t.Fatalf("%s: %d records, err %v", kind, len(entries), err)
		}
		raw, err := os.ReadFile(filepath.Join(store.Dir(), "calls", entries[0].Name()))
		if err != nil {
			t.Fatal(err)
		}
		var record struct {
			ExpiresAt string `json:"expires_at"`
		}
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		expires, err := time.Parse(time.RFC3339Nano, record.ExpiresAt)
		if err != nil || time.Until(expires) < 14*time.Minute {
			t.Fatalf("%s: the record lives until %s (err %v), want about 15 minutes", kind, record.ExpiresAt, err)
		}
	}
}

// claudeCallProof gives a Claude chat the proof of one running tool call, the way the server does:
// the hook records the call, and the server takes the record. The proof ends when the test ends.
func claudeCallProof(t *testing.T, store bus.Store, session model.Session) string {
	t.Helper()
	callID := "toolu_" + model.NewUUID()
	recordAdapterCall(t, store, session, callID)
	grant, attested, err := attestAdapterCall(store, map[string]any{"claudecode/toolUseId": callID})
	if err != nil || !attested {
		t.Fatalf("no proof for the call: attested %v err %v", attested, err)
	}
	t.Cleanup(grant.Release)
	return grant.Proof

}

// A subagent does not act as its parent: the hook of a client marks the call of
// a subagent, and the server refuses it with a plain line. Both clients name the
// field agent_id.
func TestAToolCallInsideASubagentIsRefusedForBothClients(t *testing.T) {
	for _, test := range []struct {
		kind string
		meta func(callID, native string) map[string]any
	}{
		{"claude", func(callID, _ string) map[string]any { return map[string]any{"claudecode/toolUseId": callID} }},
		{"codex", func(callID, native string) map[string]any {
			return map[string]any{"callId": callID, "threadId": native}
		}},
	} {
		store := adapterTestStore(t)
		session, _ := registerAdapterSession(t, store, test.kind)
		service := bus.Service{Store: store}
		native := strings.TrimPrefix(session.ID, test.kind+":")
		payload := func(callID, agentID string) string {
			// The key names are written out: a hook input comes from the client, so the
			// struct tags of HookInput are part of what is tested.
			fields := map[string]any{"session_id": native, "hook_event_name": "PreToolUse", "tool_use_id": callID, "tool_name": "mcp__zalki__list_agents"}
			if agentID != "" {
				fields["agent_id"] = agentID
			}
			input, _ := json.Marshal(fields)
			var out bytes.Buffer
			if err := service.Hook(t.Context(), test.kind, hookReader(test.kind, input), &out); err != nil || out.Len() != 0 {
				t.Fatalf("%s: hook error %v output %q", test.kind, err, out.String())
			}
			return callID
		}
		child := payload("call_child", "agent-123")
		_, attested, err := attestAdapterCall(store, test.meta(child, "00000000-0000-4000-8000-0000000000aa"))
		if !attested || err == nil || !strings.Contains(err.Error(), "Zalki tools work only in the main chat; hand the result to the main chat to send it.") || strings.Contains(err.Error(), "agent-123") || strings.Contains(err.Error(), child) {
			t.Fatalf("%s: a subagent call: attested %v err %v", test.kind, attested, err)
		}
		if _, _, err := attestAdapterCall(store, test.meta(child, native)); err == nil {
			t.Fatalf("%s: the record of a refused subagent call was read again", test.kind)
		}
		main := payload("call_main", "")
		grant, _, err := attestAdapterCall(store, test.meta(main, native))
		if err != nil || grant.Actor != session.ID {
			t.Fatalf("%s: the main chat after a subagent call: %+v %v", test.kind, grant, err)
		}
		grant.Release()
	}
}
