package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
)

// codexHookRunner returns a function that runs the Codex hook of the built binary.
func codexHookRunner(ctx context.Context, t *testing.T, binary, state string, env []string) func(string) string {
	t.Helper()
	return func(payload string) string {
		t.Helper()
		hook := exec.CommandContext(ctx, binary, "--state", state, "hook", "--agent", "codex")
		hook.Env, hook.Stdin = env, bytes.NewBufferString(payload)
		out, err := hook.Output()
		if err != nil {
			t.Fatalf("hook %s: %v", payload, err)
		}
		return string(out)
	}
}

// startTextIsRight says whether a start text names the chat and holds no capability.
func startTextIsRight(text, actor string) bool {
	return strings.Contains(text, actor) && !strings.Contains(text, "private capability") && !regexp.MustCompile(`[a-f0-9-]{60,}`).MatchString(text)
}

// A Codex chat is identified by what its own hooks say: the start hook registers
// it without a capability, the PreToolUse hook records the call, and the MCP
// server of the built binary finds the chat from the call's _meta.
func TestBinaryCodexCallIsIdentifiedByItsHooks(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY to exercise the built binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state := filepath.Join(t.TempDir(), "state")
	thread := "00000000-0000-4000-8000-0000000000c1"
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "CODEX_HOME=" + t.TempDir()}
	runHook := codexHookRunner(ctx, t, binary, state, env)
	if start := runHook(`{"session_id":"` + thread + `","hook_event_name":"SessionStart","source":"startup","cwd":"/fixture"}`); !startTextIsRight(start, "codex:"+thread) {
		t.Fatalf("the start text of a Codex chat: %s", start)
	}
	if out := runHook(`{"session_id":"` + thread + `","hook_event_name":"PreToolUse","tool_use_id":"call_e2e_1","tool_name":"mcp__zalki__list_agents","tool_input":{}}`); out != "" {
		t.Fatalf("the PreToolUse hook printed %q", out)
	}
	command := exec.CommandContext(ctx, binary, "--state", state, "mcp")
	command.Env = env
	session, err := mcp.NewClient(&mcp.Implementation{Name: "zalki-binary-test", Version: "0"}, nil).Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	meta := mcp.Meta{"callId": "call_e2e_1", "threadId": thread}
	checkIdentifiedCall(ctx, t, session, meta, "codex:"+thread)
	checkRefusedReplay(ctx, t, session, meta)
	checkIdentifiedSend(ctx, t, session, runHook, state, thread)
}

// checkIdentifiedSend sends a message with only to and body: the tool schema asks
// for no credentials, and the message must arrive from the Codex chat.
func checkIdentifiedSend(ctx context.Context, t *testing.T, session *mcp.ClientSession, runHook func(string) string, state, thread string) {
	t.Helper()
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	target, targetKey, err := store.Register("cursor", "00000000-0000-4000-8000-0000000000c2", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	runHook(`{"session_id":"` + thread + `","hook_event_name":"PreToolUse","tool_use_id":"call_e2e_send","tool_name":"mcp__zalki__send_message","tool_input":{}}`)
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Meta: mcp.Meta{"callId": "call_e2e_send", "threadId": thread}, Arguments: map[string]any{"to": target.ID, "body": "from an identified chat"}})
	if err != nil || result.IsError {
		t.Fatalf("the identified send failed: %+v %v", result, err)
	}
	messages, err := historyForQueryTest(store, target.ID, targetKey)
	if err != nil || len(messages) != 1 || messages[0].From != "codex:"+thread || messages[0].Body != "from an identified chat" {
		t.Fatalf("messages at the target: %+v %v", messages, err)
	}
}

func checkIdentifiedCall(ctx context.Context, t *testing.T, session *mcp.ClientSession, meta mcp.Meta, actor string) {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Meta: meta})
	if err != nil || result.IsError {
		t.Fatalf("the identified call failed: %+v %v", result, err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if !bytes.Contains(raw, []byte(`"self":true`)) || !bytes.Contains(raw, []byte(actor)) {
		t.Fatalf("the caller was not marked: %s", raw)
	}
}

func checkRefusedReplay(ctx context.Context, t *testing.T, session *mcp.ClientSession, meta mcp.Meta) {
	t.Helper()
	again, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Meta: meta})
	if err != nil || !again.IsError {
		t.Fatalf("a second call with the same id was accepted: %+v %v", again, err)
	}
	text, _ := json.Marshal(again)
	if !strings.Contains(string(text), "open /hooks") || strings.Contains(string(text), "call_e2e_1") {
		t.Fatalf("the refusal text: %s", text)
	}
}
