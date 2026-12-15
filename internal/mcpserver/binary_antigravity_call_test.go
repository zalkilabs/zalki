package mcpserver

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
)

// An Antigravity chat is identified by the conversation id that its tool calls
// carry: its model-call hook registers it and tells it its actor without a
// capability, and the MCP server of the built binary finds the chat from _meta.
func TestBinaryAntigravityCallIsIdentifiedByItsConversation(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY to exercise the built binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	state := filepath.Join(t.TempDir(), "state")
	conversation := "00000000-0000-4000-8000-0000000000e1"
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	hook := exec.CommandContext(ctx, binary, "--state", state, "hook", "--agent", "antigravity")
	hook.Env = env
	hook.Stdin = bytes.NewBufferString(`{"hookEventName":"PreInvocation","conversationId":"` + conversation + `","cwd":"/fixture","workspacePaths":["/fixture"],"transcriptPath":"/fixture/t.jsonl","artifactDirectoryPath":"/fixture/a","modelName":"m","lastUserInput":"hi","invocationNum":0,"initialNumSteps":0}`)
	out, err := hook.Output()
	if err != nil || !startTextIsRight(string(out), "antigravity:"+conversation) {
		t.Fatalf("the model-call hook: %s %v", out, err)
	}
	command := exec.CommandContext(ctx, binary, "--state", state, "mcp")
	command.Env = env
	session, err := mcp.NewClient(&mcp.Implementation{Name: "zalki-binary-test", Version: "0"}, nil).Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	meta := mcp.Meta{"antigravity.google/conversation_id": conversation}
	checkIdentifiedCall(ctx, t, session, meta, "antigravity:"+conversation)
	// There is no record to spend: the same conversation can call again.
	checkIdentifiedCall(ctx, t, session, meta, "antigravity:"+conversation)
	checkAntigravitySend(ctx, t, session, state, conversation)
	unknown, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Meta: mcp.Meta{"antigravity.google/conversation_id": "00000000-0000-4000-8000-0000000000e2"}})
	if err != nil || !unknown.IsError || !strings.Contains(fmtResult(unknown), "does not know this chat") {
		t.Fatalf("a conversation Zalki does not know: %+v %v", unknown, err)
	}
}

// checkAntigravitySend sends a message with only to and body, as the conversation.
func checkAntigravitySend(ctx context.Context, t *testing.T, session *mcp.ClientSession, state, conversation string) {
	t.Helper()
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	target, targetKey, err := store.Register("cursor", "00000000-0000-4000-8000-0000000000e3", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Meta: mcp.Meta{"antigravity.google/conversation_id": conversation}, Arguments: map[string]any{"to": target.ID, "body": "from an identified conversation"}})
	if err != nil || result.IsError {
		t.Fatalf("the identified send failed: %+v %v", result, err)
	}
	messages, err := historyForQueryTest(store, target.ID, targetKey)
	if err != nil || len(messages) != 1 || messages[0].From != "antigravity:"+conversation || messages[0].Body != "from an identified conversation" {
		t.Fatalf("messages at the target: %+v %v", messages, err)
	}
}
