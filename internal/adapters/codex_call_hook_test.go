package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/clientconfig"
	"github.com/zalkilabs/zalki/internal/model"
)

func codexPreToolUse(t *testing.T, service *bus.Service, native, toolUseID string) (string, error) {
	t.Helper()
	input, err := json.Marshal(agent.HookInput{SessionID: native, Event: "PreToolUse", ToolUseID: toolUseID, ToolName: "mcp__zalki__send_message"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = service.Hook(t.Context(), "codex", bytes.NewReader(input), &out)
	return out.String(), err
}

func callRecords(t *testing.T, store bus.Store) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(store.Dir(), "calls"))
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestACodexPreToolUseHookRecordsTheCallForItsChat(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "codex")
	service := bus.Service{Store: store}
	native := strings.TrimPrefix(session.ID, "codex:")
	before := adapterTestSession(t, store, session.ID)
	out, err := codexPreToolUse(t, &service, native, "call_abc123")
	if err != nil || out != "" {
		t.Fatalf("the hook must succeed and print nothing: %q %v", out, err)
	}
	after := adapterTestSession(t, store, session.ID)
	if after.State != before.State || after.UpdatedAt != before.UpdatedAt || after.Generation != before.Generation {
		t.Fatalf("a PreToolUse hook changed the session: %+v -> %+v", before, after)
	}
	grant, attested, err := attestAdapterCall(store, map[string]any{"callId": "call_abc123", "threadId": native})
	if err != nil || !attested || grant.Actor != session.ID {
		t.Fatalf("grant %+v attested %v err %v", grant, attested, err)
	}
	grant.Release()
}

func TestACodexCallIsRefusedWhenAnotherChatClaimsIt(t *testing.T) {
	store := adapterTestStore(t)
	first, _ := registerAdapterSession(t, store, "codex")
	second, _ := registerAdapterSession(t, store, "codex")
	service := bus.Service{Store: store}
	if _, err := codexPreToolUse(t, &service, strings.TrimPrefix(first.ID, "codex:"), "call_1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := attestAdapterCall(store, map[string]any{"callId": "call_1", "threadId": strings.TrimPrefix(second.ID, "codex:")}); err == nil {
		t.Fatal("a call of one chat was accepted for another")
	}
}

func TestACodexPreToolUseHookOfAnUnknownChatLeavesNothing(t *testing.T) {
	store := adapterTestStore(t)
	service := bus.Service{Store: store}
	if _, err := codexPreToolUse(t, &service, model.NewUUID(), "call_1"); err != nil {
		t.Fatalf("an unknown chat must not fail the client: %v", err)
	}
	if n := callRecords(t, store); n != 0 {
		t.Fatalf("%d records for an unknown chat", n)
	}
}

func TestACodexPreToolUseHookWithoutACallIDFails(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "codex")
	service := bus.Service{Store: store}
	if _, err := codexPreToolUse(t, &service, strings.TrimPrefix(session.ID, "codex:"), ""); err == nil {
		t.Fatal("a hook without a call id succeeded")
	}
	if n := callRecords(t, store); n != 0 {
		t.Fatalf("%d records without a call id", n)
	}
}

func TestACodexPreToolUseHookNeverTouchesAnotherKind(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "cursor")
	service := bus.Service{Store: store}
	input, _ := json.Marshal(agent.HookInput{SessionID: strings.TrimPrefix(session.ID, "cursor:"), Event: "PreToolUse", ToolUseID: "call_1", ToolName: "mcp__zalki__send_message"})
	var out bytes.Buffer
	if err := service.Hook(t.Context(), "codex", bytes.NewReader(input), &out); err != nil {
		t.Fatalf("a Codex hook for a chat Zalki does not know as Codex must end quietly: %v", err)
	}
	if n := callRecords(t, store); n != 0 {
		t.Fatalf("%d records for another kind", n)
	}
}

func TestOnlyAdaptersThatNameTheirCallsMapPreToolUse(t *testing.T) {
	registry := adapterTestStore(t).Registry()
	for _, kind := range registry.Kinds() {
		adapter, err := registry.Lookup(kind)
		if err != nil {
			t.Fatal(err)
		}
		source, named := adapter.(agent.CallSourceAdapter)
		_, mapped := adapter.Descriptor().Hooks[agent.PreToolUse]
		// A client that names the chat and not the call has no hook before a call.
		wantMapped := named && !source.CallSource().Direct
		if wantMapped != mapped {
			t.Errorf("%s: names its calls %v, maps PreToolUse %v", kind, named, mapped)
		}
	}
}

func TestACodexCallWithoutAHookRecordSaysWhereToLook(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "codex")
	_, attested, err := attestAdapterCall(store, map[string]any{"callId": "call_none", "threadId": strings.TrimPrefix(session.ID, "codex:")})
	if !attested || err == nil || !strings.Contains(err.Error(), "open /hooks") || strings.Contains(err.Error(), "call_none") {
		t.Fatalf("attested %v err %v", attested, err)
	}
}

func TestACodexPreToolUseHookRecordsOnlyTheZalkiTools(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "codex")
	service := bus.Service{Store: store}
	native := strings.TrimPrefix(session.ID, "codex:")
	for _, name := range []string{"", "Bash", "mcp__other__send_message", "xmcp__zalki__send_message", "zalki"} {
		input, _ := json.Marshal(agent.HookInput{SessionID: native, Event: "PreToolUse", ToolUseID: "call_other", ToolName: name})
		var out bytes.Buffer
		if err := service.Hook(t.Context(), "codex", bytes.NewReader(input), &out); err != nil || out.Len() != 0 {
			t.Fatalf("tool %q: hook error %v output %q", name, err, out.String())
		}
	}
	if n := callRecords(t, store); n != 0 {
		t.Fatalf("%d records for tools that are not Zalki's", n)
	}
	if _, err := codexPreToolUse(t, &service, native, "call_zalki"); err != nil || callRecords(t, store) != 1 {
		t.Fatalf("a Zalki tool was not recorded: %v", err)
	}
}

func TestTheHookMatcherNamesTheSamePrefixAsCore(t *testing.T) {
	if got := strings.TrimSuffix(strings.TrimPrefix(clientconfig.ZalkiToolMatcher, "^"), ".*$"); got != agent.ZalkiToolPrefix {
		t.Fatalf("the hook matcher selects %q, core records %q", got, agent.ZalkiToolPrefix)
	}
}
