package mcpserver

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
)

func TestMCPDiscoveryOutputShortensCWD(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	agents := []bus.AgentInfo{{ID: "codex:" + fakeMessageID, CWD: filepath.Join(home, "work"), ApprovalHeld: 3}}
	client, ctx := fakeClient(t, rowsBus{fakeBus: &fakeBus{}, rows: agents})
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents"})
	if err != nil || result.IsError {
		t.Fatal("list_agents failed", err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var output Output[[]map[string]any]
	if err := json.Unmarshal(raw, &output); err != nil || len(output.Data) != 1 {
		t.Fatal("missing discovery row", err)
	}
	row := output.Data[0]
	if _, leaksHeld := row["approval_held"]; row["cwd"] != "~/work" || leaksHeld {
		t.Fatalf("unexpected discovery row: %s", raw)
	}
	if agents[0].CWD != filepath.Join(home, "work") {
		t.Fatal("discovery projection rewrote its input")
	}
}
