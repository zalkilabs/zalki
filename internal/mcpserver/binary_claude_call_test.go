package mcpserver

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// claudeHookRunner returns a function that runs the Claude hook of the built binary.
func claudeHookRunner(ctx context.Context, t *testing.T, binary, state string, env []string) func(string) string {
	t.Helper()
	return func(payload string) string {
		t.Helper()
		hook := exec.CommandContext(ctx, binary, "--state", state, "hook", "--agent", "claude")
		hook.Env, hook.Stdin = env, bytes.NewBufferString(payload)
		out, err := hook.Output()
		if err != nil {
			t.Fatalf("hook %s: %v", payload, err)
		}
		return string(out)
	}
}

// A Claude chat is identified by its own hooks: the start hook registers it
// without a capability, the PreToolUse hook records the call by its tool_use_id,
// and the MCP server of the built binary finds the chat from the call's _meta.
func TestBinaryClaudeCallIsIdentifiedByItsHooks(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY to exercise the built binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state := filepath.Join(t.TempDir(), "state")
	session := "00000000-0000-4000-8000-0000000000d1"
	// A unix socket path is short on macOS: the usual temp folder is too long.
	socketDir, err := os.MkdirTemp("/tmp", "zkc")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket := filepath.Join(socketDir, "c.sock")
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "CLAUDE_CONFIG_DIR=" + t.TempDir(), "CLAUDE_CODE_MESSAGING_SOCKET=" + socket, "CLAUDE_CODE_SESSION_ID=" + session}
	runHook := claudeHookRunner(ctx, t, binary, state, env)
	if start := runHook(`{"session_id":"` + session + `","hook_event_name":"SessionStart","source":"startup","cwd":"/fixture","transcript_path":"/fixture/chat.jsonl"}`); !startTextIsRight(start, "claude:"+session) {
		t.Fatalf("the start text of a Claude chat: %s", start)
	}
	if out := runHook(`{"session_id":"` + session + `","hook_event_name":"PreToolUse","transcript_path":"/fixture/chat.jsonl","tool_use_id":"toolu_e2e_1","tool_name":"mcp__zalki__list_agents","tool_input":{}}`); out != "" {
		t.Fatalf("the PreToolUse hook printed %q", out)
	}
	command := exec.CommandContext(ctx, binary, "--state", state, "mcp")
	command.Env = env
	client, err := mcp.NewClient(&mcp.Implementation{Name: "zalki-binary-test", Version: "0"}, nil).Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	meta := mcp.Meta{"claudecode/toolUseId": "toolu_e2e_1"}
	checkIdentifiedCall(ctx, t, client, meta, "claude:"+session)
	again, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Meta: meta})
	if err != nil || !again.IsError {
		t.Fatalf("a second call with the same id was accepted: %+v %v", again, err)
	}
	if text := fmtResult(again); !strings.Contains(text, "restart this session") || strings.Contains(text, "toolu_e2e_1") {
		t.Fatalf("the refusal text: %s", text)
	}
}

func fmtResult(result *mcp.CallToolResult) string {
	var out strings.Builder
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			out.WriteString(text.Text)
		}
	}
	return out.String()
}
