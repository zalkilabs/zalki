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

// failedTurnBus is a fake bus that shows the chat "codex:failed" as ready after a failed turn.
// It counts the questions.
type failedTurnBus struct {
	rowsBus
	asked *int
}

func (f failedTurnBus) ShowFailedTurns(_, _ string, rows []bus.AgentInfo) []bus.AgentInfo {
	*f.asked++
	shown := make([]bus.AgentInfo, len(rows))
	copy(shown, rows)
	for i, row := range shown {
		if row.ID == "codex:failed" {
			shown[i].State, shown[i].LastTurn = "", "failed"
		}
	}
	return shown
}

func failedTurnRows() []bus.AgentInfo {
	old := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	return []bus.AgentInfo{
		{ID: "codex:failed", Name: "worker", State: model.StateBusy, UpdatedAt: old},
		{ID: "codex:working", Name: "other", State: model.StateBusy, UpdatedAt: old},
	}
}

func TestListAgentsShowsAChatAfterAFailedTurnAsReady(t *testing.T) {
	asked := 0
	client, ctx := fakeClient(t, failedTurnBus{rowsBus{&fakeBus{}, failedTurnRows()}, &asked})
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"include_idle": true}})
	if err != nil || result.IsError {
		t.Fatalf("list_agents: %+v %v", result, err)
	}
	encoded, _ := json.Marshal(result.StructuredContent)
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(encoded, &out); err != nil || len(out.Data) != 2 {
		t.Fatalf("output %s: %v", encoded, err)
	}
	failed, working := out.Data[0], out.Data[1]
	if _, hasState := failed["state"]; hasState || failed["last_turn"] != "failed" || working["state"] != "busy" || working["last_turn"] != nil || asked != 1 {
		t.Fatalf("failed = %v, working = %v, asked %d", failed, working, asked)
	}
}

func TestListAgentsWorksWithABusThatCannotShowFailedTurns(t *testing.T) {
	client, ctx := fakeClient(t, rowsBus{&fakeBus{}, failedTurnRows()})
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"include_idle": true}})
	if err != nil || result.IsError {
		t.Fatalf("list_agents: %+v %v", result, err)
	}
	if encoded, _ := json.Marshal(result.StructuredContent); strings.Contains(string(encoded), "last_turn") {
		t.Fatalf("output %s", encoded)
	}
}

func TestOnlyListAgentsAsksAboutFailedTurns(t *testing.T) {
	asked := 0
	service := failedTurnBus{rowsBus{&fakeBus{}, failedTurnRows()}, &asked}
	message := model.Message{ID: "m", To: "codex:failed", Status: model.StatusPendingActivity, BusyDelivery: model.DeliveryBetweenTools}
	sent, err := sentReceipt(service, toolArgs{})(message, nil)
	if err != nil || asked != 0 || strings.Contains(sent.Note, "failed") {
		t.Fatalf("send: note = %q, asked %d, err %v", sent.Note, asked, err)
	}
	if _, err := replyReceipt(service, toolArgs{})(message, nil); err != nil || asked != 0 {
		t.Fatalf("reply: asked %d, err %v", asked, err)
	}
	if rows := discoveryRows(service, toolArgs{}); asked != 0 || len(rows) != 2 || rows[0].LastTurn != "" {
		t.Fatalf("discovery rows = %+v, asked %d", rows, asked)
	}
	if _, err := service.Send(t.Context(), bus.SendRequest{}); err != nil || asked != 0 {
		t.Fatalf("Send asked %d, err %v", asked, err)
	}
}

func TestAGrokClientPassesTheQuestionOn(t *testing.T) {
	asked := 0
	service := grokBus{Bus: failedTurnBus{rowsBus{&fakeBus{}, failedTurnRows()}, &asked}}
	shown := withFailedTurns(service, "a", "k", failedTurnRows())
	if asked != 1 || shown[0].LastTurn != "failed" {
		t.Fatalf("shown = %+v, asked %d", shown, asked)
	}
}

func TestAnOldChatAfterAFailedTurnStaysInTheDefaultList(t *testing.T) {
	asked := 0
	old := time.Now().Add(-400 * 24 * time.Hour).UTC().Format(time.RFC3339)
	rows := []bus.AgentInfo{{ID: "codex:failed", Name: "worker", State: model.StateBusy, UpdatedAt: old}, {ID: "codex:quiet", Name: "quiet", UpdatedAt: old}}
	client, ctx := fakeClient(t, failedTurnBus{rowsBus{&fakeBus{}, rows}, &asked})
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("list_agents: %+v %v", result, err)
	}
	encoded, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(encoded), `"last_turn":"failed"`) || strings.Contains(string(encoded), "codex:quiet") {
		t.Fatalf("default list = %s: the chat after a failed turn must stay, the quiet old chat is hidden", encoded)
	}
}
