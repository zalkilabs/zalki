package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func listAgents(t *testing.T, service Bus, arguments map[string]any) DiscoveryOutput {
	t.Helper()
	client, ctx := fakeClient(t, service)
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: arguments})
	if err != nil || result.IsError {
		t.Fatalf("list_agents: %+v %v", result, err)
	}
	var output DiscoveryOutput
	encoded, _ := json.Marshal(result.StructuredContent)
	if err := json.Unmarshal(encoded, &output); err != nil {
		t.Fatal(err)
	}
	return output
}

// Sessions of unknown liveness that were idle for days are left out of
// list_agents, and the result says how many; include_idle lists them. The
// caller's own row stays, and a session waiting at a permission prompt too.
func TestListAgentsHidesIdleSessionsAndSaysHowMany(t *testing.T) {
	at := func(age time.Duration) string { return time.Now().Add(-age).UTC().Format(time.RFC3339) }
	rows := []bus.AgentInfo{
		{ID: "codex:old1", UpdatedAt: at(100 * time.Hour)},
		{ID: "codex:old2", UpdatedAt: at(200 * time.Hour), State: model.StateBusy},
		{ID: "codex:new", UpdatedAt: at(time.Hour)},
		{ID: "claude:alive", UpdatedAt: at(100 * time.Hour), Liveness: model.LivenessAlive},
		{ID: "codex:prompt", UpdatedAt: at(100 * time.Hour), State: model.StateApproval},
		{ID: "codex:self", UpdatedAt: at(100 * time.Hour), Self: true},
	}
	service := rowsBus{fakeBus: &fakeBus{}, rows: rows}
	output := listAgents(t, service, map[string]any{})
	ids := make([]string, 0, len(output.Data))
	for _, row := range output.Data {
		ids = append(ids, row.ID)
	}
	if output.HiddenIdle != 2 || strings.Join(ids, " ") != "codex:new claude:alive codex:prompt codex:self" {
		t.Fatalf("hidden %d, listed %v", output.HiddenIdle, ids)
	}
	all := listAgents(t, service, map[string]any{"include_idle": true})
	if all.HiddenIdle != 0 || len(all.Data) != len(rows) {
		t.Fatalf("include_idle: hidden %d, listed %d of %d", all.HiddenIdle, len(all.Data), len(rows))
	}
	if again := listAgents(t, service, map[string]any{"include_idle": false}); again.HiddenIdle != 2 {
		t.Fatalf("include_idle false: hidden %d", again.HiddenIdle)
	}
}

// A hidden session is still the receiver of a send, and the result says that it
// shows no activity for days.
func TestSendToAHiddenSessionSaysItHasNoActivityForDays(t *testing.T) {
	old := time.Now().Add(-100 * time.Hour).UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:old", Name: "probe", UpdatedAt: old}}
	service := rowsBus{fakeBus: &fakeBus{}, rows: rows}
	sent, err := sentReceipt(service, toolArgs{})(model.Message{ID: "m", To: "codex:old", Status: model.StatusTransportWritten}, nil)
	if err != nil || len(sent.Warnings) != 1 || !strings.HasSuffix(sent.Warnings[0], " (4 days). Zalki cannot tell if it is open.") {
		t.Fatalf("warnings %v, err %v", sent.Warnings, err)
	}
}
