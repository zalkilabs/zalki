package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
)

func TestShortWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(home, "link-out")
	if err := os.Symlink(root, insideLink); err != nil {
		t.Fatal(err)
	}
	outsideLink := filepath.Join(root, "link-in")
	if err := os.Symlink(home, outsideLink); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, home, cwd, want string
	}{
		{"child", "/home/alex", "/home/alex/dev/code", "~/dev/code"},
		{"home", "/home/alex", "/home/alex", "~"},
		{"temporary", "/home/alex", "/tmp/work", "/tmp/work"},
		{"mounted", "/home/alex", "/Volumes/work", "/Volumes/work"},
		{"other user", "/home/alex", "/home/sam/code", "/home/sam/code"},
		{"shared prefix", "/home/alex", "/home/alex2/dev", "/home/alex2/dev"},
		{"recorded link path", home, insideLink, "~/link-out"},
		{"outside link path", home, outsideLink, outsideLink},
		{"unknown home", "", "/home/alex/dev", "/home/alex/dev"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shortWorkingDirectory(test.cwd, test.home); got != test.want {
				t.Errorf("shortWorkingDirectory(%q, %q) = %q, want %q", test.cwd, test.home, got, test.want)
			}
		})
	}
}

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
