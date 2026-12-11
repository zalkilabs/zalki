package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestOldMCPReadDuringUpgradeLeavesAnUnknownOutcomeOnReplacement(t *testing.T) {
	current, prior := os.Getenv("ZALKI_TEST_BINARY"), os.Getenv("ZALKI_TEST_PRIOR_BINARY")
	if current == "" || prior == "" {
		t.Skip("set ZALKI_TEST_BINARY and ZALKI_TEST_PRIOR_BINARY to test a live prior MCP")
	}
	dir := t.TempDir()
	binary, state := filepath.Join(dir, "zalki"), filepath.Join(dir, "state")
	copyUpgradeFixtureBinary(t, prior, binary)
	ctx, cancel := mcpStageContext(t, binary)
	defer cancel()
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	sender, senderKey, receiver, receiverKey := registerPair(t, store, "cursor", model.NewUUID(), "cursor", model.NewUUID())

	old := connectUpgradeMCP(t, ctx, binary, state)
	copyUpgradeFixtureBinary(t, current, binary+".new")
	if err := os.Rename(binary+".new", binary); err != nil {
		t.Fatal(err)
	}
	active := connectUpgradeMCP(t, ctx, binary, state)
	id := model.NewUUID()
	const body = "pending body across an in-place upgrade"
	callDeliveryFixtureTool(t, ctx, active, "send_message", map[string]any{
		"actor": sender.ID, "capability": senderKey, "to": receiver.ID, "message_id": id, "body": body,
	})
	messagePath := filepath.Join(state, "messages", id+".json")
	before := readUpgradeRecord(t, messagePath)
	read := callDeliveryFixtureTool(t, ctx, old, "list_messages", map[string]any{
		"actor": receiver.ID, "capability": receiverKey, "message_id": id,
	})
	if read.Runtime == nil || !read.Runtime.NeedsRestart || len(read.Data.Messages) != 1 || read.Data.Messages[0].Body != body {
		t.Fatal("the still-loaded prior MCP did not return the new body with its restart warning")
	}
	if after := readUpgradeRecord(t, messagePath); !bytes.Equal(before, after) {
		t.Fatal("the prior MCP unexpectedly changed the delivery record")
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	replaceUpgradeFixtureChat(t, ctx, binary, state, receiver.NativeID)
	audit := callDeliveryFixtureTool(t, ctx, active, "list_messages", map[string]any{
		"actor": sender.ID, "capability": senderKey, "message_id": id, "sent": true,
	})
	if len(audit.Data.Messages) != 1 || audit.Data.Messages[0].State != stateUnknown || audit.Data.Messages[0].Error != model.RestartedChatNote {
		t.Fatalf("sender history after replacement = %+v, want unknown", audit.Data.Messages)
	}
}

func copyUpgradeFixtureBinary(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.WriteFile(dst, readUpgradeRecord(t, src), 0700); err != nil {
		t.Fatal(err)
	}
}

func readUpgradeRecord(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func connectUpgradeMCP(t *testing.T, ctx context.Context, binary, state string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "upgrade-fixture", Version: "0"}, nil)
	command := exec.CommandContext(ctx, binary, "--state", state, "mcp")
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

type upgradeToolResult struct {
	Data    MessagePage        `json:"data"`
	Runtime *bus.RuntimeStatus `json:"runtime"`
}

func callDeliveryFixtureTool(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, arguments map[string]any) (value upgradeToolResult) {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil || result.IsError {
		t.Fatalf("%s: %+v %v", name, result, err)
	}
	if name == "list_messages" {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
	}
	return value
}

func replaceUpgradeFixtureChat(t *testing.T, ctx context.Context, binary, state, conversation string) {
	t.Helper()
	home := t.TempDir()
	for _, event := range []string{"sessionEnd", "sessionStart"} {
		command := exec.CommandContext(ctx, binary, "--state", state, "hook", "--agent", "cursor")
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
		command.Stdin = strings.NewReader(`{"conversation_id":"` + conversation + `","hook_event_name":"` + event + `","cwd":"/fixture"}`)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", event, err, out)
		}
	}
}
