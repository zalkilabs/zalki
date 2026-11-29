package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestInactiveReceiverWarningStartsAtFourHours(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	row := func(age time.Duration) bus.AgentInfo {
		return bus.AgentInfo{ID: "codex:one", Name: "reviewer", UpdatedAt: now.Add(-age).Format(time.RFC3339)}
	}
	if got := sendWarnings([]bus.AgentInfo{row(4*time.Hour - time.Second)}, "codex:one", now); len(got) != 0 {
		t.Fatalf("just under 4 hours warned: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(4 * time.Hour)}, "codex:one", now); len(got) != 1 {
		t.Fatalf("exactly 4 hours did not warn: %v", got)
	}
	got := sendWarnings([]bus.AgentInfo{row(10*time.Hour + 5*time.Minute)}, "codex:one", now)
	if len(got) != 1 || !strings.HasPrefix(got[0], "reviewer has had no activity since 2026-11-28T") || !strings.HasSuffix(got[0], " (10 h 5 min). It may not read this soon.") {
		t.Fatalf("warnings = %v", got)
	}
	unnamed := bus.AgentInfo{ID: "codex:one", UpdatedAt: now.Add(-5 * time.Hour).Format(time.RFC3339)}
	if got := sendWarnings([]bus.AgentInfo{unnamed}, "codex:one", now); len(got) != 1 || !strings.HasPrefix(got[0], "codex:one has had no activity") {
		t.Fatalf("a session without a name is named by its ID: %v", got)
	}
	if got := sendWarnings(nil, "codex:one", now); got != nil {
		t.Fatalf("no discovery rows warned: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(9 * time.Hour)}, "codex:other", now); got != nil {
		t.Fatalf("another receiver warned: %v", got)
	}
}

func TestHeldQueueWarningNeedsTwoMessagesAndReplacesTheInactiveOne(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	old := now.Add(-9 * time.Hour).Format(time.RFC3339)
	row := bus.AgentInfo{ID: "codex:one", Name: "reviewer", UpdatedAt: old, State: model.StateApproval, ApprovalSince: old, ApprovalHeld: 1}
	if got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now); got != nil {
		t.Fatalf("one held message and a waiting session warned: %v", got)
	}
	row.ApprovalHeld = 5
	unreadable := row
	unreadable.ApprovalSince = ""
	if got := sendWarnings([]bus.AgentInfo{unreadable}, "codex:one", now); got != nil {
		t.Fatalf("a queue with no known start warned: %v", got)
	}
	got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now)
	if len(got) != 1 || !strings.HasPrefix(got[0], "5 messages are held for reviewer's permission prompt, the oldest since 2026-11-28T") || !strings.HasSuffix(got[0], ". Its owner has to answer the prompt.") {
		t.Fatalf("warnings = %v", got)
	}
}

func TestSameNameWarningListsOnlyOtherLiveSessions(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	fresh := now.Format(time.RFC3339)
	rows := []bus.AgentInfo{
		{ID: "codex:one", Name: "reviewer", UpdatedAt: fresh},
		{ID: "claude:two", Name: "reviewer", UpdatedAt: fresh},
		{ID: "claude:retired", Name: "reviewer", UpdatedAt: fresh, State: model.StateRetired},
		{ID: "claude:gone", Name: "reviewer", UpdatedAt: fresh, Liveness: model.LivenessExited},
		{ID: "claude:other", Name: "writer", UpdatedAt: fresh},
	}
	got := sendWarnings(rows, "codex:one", now)
	if len(got) != 1 || got[0] != "1 other live session(s) have the name reviewer: claude:two." {
		t.Fatalf("warnings = %v", got)
	}
	if got := sendWarnings(rows, "claude:other", now); got != nil {
		t.Fatalf("a unique name warned: %v", got)
	}
}

func TestSendResultShowsTheHeldQueueAndTheFullQueueErrorInLocalTime(t *testing.T) {
	for _, variable := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR"} {
		t.Setenv(variable, t.TempDir())
	}
	service := newTestService(t)
	store := service.Store
	from, key, to, _ := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000031", "codex", "00000000-0000-4000-8000-000000000032")
	if err := store.Update(to.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	client, ctx := testClient(t, service)
	send := func(body string) (*mcp.CallToolResult, Output[DeliveryReceipt]) {
		t.Helper()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"actor": from.ID, "capability": key, "to": to.ID, "body": body}})
		if err != nil {
			t.Fatal(err)
		}
		var output Output[DeliveryReceipt]
		encoded, _ := json.Marshal(result.StructuredContent)
		_ = json.Unmarshal(encoded, &output)
		return result, output
	}
	if _, first := send("one"); len(first.Data.Warnings) != 0 {
		t.Fatalf("the first held message warned: %v", first.Data.Warnings)
	}
	_, second := send("two")
	if len(second.Data.Warnings) != 1 || !strings.HasPrefix(second.Data.Warnings[0], "2 messages are held for "+to.ID+"'s permission prompt, the oldest since ") {
		t.Fatalf("second held message warnings = %v", second.Data.Warnings)
	}
	var last *mcp.CallToolResult
	for i := 0; i < 7; i++ {
		last, _ = send("more")
	}
	if !last.IsError {
		t.Fatal("the ninth message was not refused")
	}
	text := last.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "too many messages (8) are waiting for "+to.ID+"'s permission prompt (since 20") || !strings.Contains(text, "+02:00). Ask its owner") || !strings.Contains(text, "Ask its owner to answer the prompt") {
		t.Fatalf("full queue error: %s", text)
	}
}

func TestFullQueueTimeIsLocalOnlyForTheMCPText(t *testing.T) {
	err := model.NewError(model.CodeUnavailable, "too many messages (8) are waiting for x's permission prompt (since 2026-11-01T10:00:02.5Z). Ask its owner.")
	want := "unavailable: too many messages (8) are waiting for x's permission prompt (since 2026-11-01T12:00:02.5+02:00). Ask its owner."
	if got := localErrorText(err); got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	other := model.NewError(model.CodeInvalidInput, "(since 2026-11-01T10:00:02Z)")
	if got := localErrorText(other); got != other.Error() {
		t.Fatalf("another error changed: %q", got)
	}
}

// rowsBus is a fake bus whose discovery returns fixed rows.
type rowsBus struct {
	*fakeBus
	rows []bus.AgentInfo
}

func (r rowsBus) DiscoverWithWarnings(string, string) ([]bus.AgentInfo, int, error) {
	return r.rows, 0, nil
}

func TestWarningsComeOnlyWithASentMessage(t *testing.T) {
	old := time.Now().Add(-6 * time.Hour).UTC().Format(time.RFC3339)
	service := rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{{ID: "codex:one", Name: "reviewer", UpdatedAt: old}}}
	sent, err := sentReceipt(service, toolArgs{})(model.Message{ID: "m", To: "codex:one"}, nil)
	if err != nil || sent.ToName != "reviewer" || len(sent.Warnings) != 1 {
		t.Fatalf("sent = %+v %v", sent, err)
	}
	failed, err := sentReceipt(service, toolArgs{})(model.Message{ID: "m", To: "codex:one"}, errors.New("refused"))
	if err == nil || len(failed.Warnings) != 0 {
		t.Fatalf("a refused send carried warnings: %+v %v", failed, err)
	}
}
