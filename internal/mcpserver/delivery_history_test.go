package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func historyWords(views []historyStep) string {
	words := make([]string, 0, len(views))
	for _, view := range views {
		words = append(words, view.event)
	}
	return strings.Join(words, " ")
}

func TestHistoryViewNamesEachStepInPlainWords(t *testing.T) {
	msg := model.Message{To: "codex:one", History: []model.HistoryEntry{
		{At: "2026-11-28T10:00:00.000000000Z", Status: model.StatusAttempting},
		{At: "2026-11-28T10:00:01.000000000Z", Status: model.StatusApprovalBlocked, Held: true},
		{At: "2026-11-28T18:31:00.000000000Z", Status: model.StatusAttempting},
		{At: "2026-11-28T18:31:01.000000000Z", Status: model.StatusSubmitted},
		{At: "2026-11-28T18:40:00.000000000Z", Status: model.StatusSubmitted, Acknowledged: true},
	}}
	views := historySteps(msg)
	if got, want := historyWords(views), "created held released delivered read"; got != want {
		t.Fatalf("words = %q, want %q", got, want)
	}
	if views[0].at != "2026-11-28T12:00:00+02:00" {
		t.Fatalf("views = %+v", views)
	}
	if got := heldFor(msg); got != "8 h 30 min" {
		t.Fatalf("held for %q", got)
	}
}

func TestHistoryViewReleaseToAHookDeliveredReceiver(t *testing.T) {
	msg := model.Message{To: "cursor:one", History: []model.HistoryEntry{
		{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting},
		{At: "2026-11-28T10:00:01Z", Status: model.StatusApprovalBlocked, Held: true},
		{At: "2026-11-28T10:30:00Z", Status: model.StatusPendingActivity},
	}}
	if got, want := historyWords(historySteps(msg)), "created held released"; got != want {
		t.Fatalf("words = %q, want %q", got, want)
	}
}

func TestHistoryViewForFailureUnknownAndPluginInbox(t *testing.T) {
	failed := model.Message{To: "codex:one", History: []model.HistoryEntry{
		{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting},
		{At: "2026-11-28T10:00:01Z", Status: model.StatusApprovalBlocked, Held: true},
		{At: "2026-11-28T10:05:00Z", Status: model.StatusNotSent},
	}}
	if got, want := historyWords(historySteps(failed)), "created held failed"; got != want {
		t.Fatalf("failed message: %q, want %q", got, want)
	}
	if got := heldFor(failed); got != "4 min" {
		t.Fatalf("a refused hold lasted %q", got)
	}
	unknown := model.Message{To: "codex:one", History: []model.HistoryEntry{{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting}, {At: "2026-11-28T10:00:01Z", Status: model.StatusUnknownWrite}}}
	if got := historyWords(historySteps(unknown)); got != "created unknown" {
		t.Fatalf("unknown delivery: %q", got)
	}
	stored := model.Message{To: "plugin:abc", History: []model.HistoryEntry{{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting}, {At: "2026-11-28T10:00:01Z", Status: model.StatusSubmitted}}}
	if got := historyWords(historySteps(stored)); got != "created queued" {
		t.Fatalf("a plugin inbox message is stored, not delivered: %q", got)
	}
	if views := historySteps(model.Message{}); views != nil {
		t.Fatalf("an older message shows history: %+v", views)
	}
	if got := heldFor(model.Message{History: []model.HistoryEntry{{At: "2026-11-28T10:00:00Z", Status: model.StatusApprovalBlocked, Held: true}}}); got != "" {
		t.Fatalf("a message that is still held shows %q", got)
	}
}

// A sender sees the history of its own messages in list_messages, and the
// receiver does not get it for the same message.
func TestListMessagesShowsTheHistoryOfASentMessageOnlyToTheSender(t *testing.T) {
	for _, variable := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR"} {
		t.Setenv(variable, t.TempDir())
	}
	service := newTestService(t)
	store := service.Store
	from, fromKey, to, _ := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000041", "codex", "00000000-0000-4000-8000-000000000042")
	if err := store.Update(to.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}
	client, ctx := testClient(t, service)
	sent, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"actor": from.ID, "capability": fromKey, "to": to.ID, "body": "history fixture"}})
	if err != nil || sent.IsError {
		t.Fatal("send failed", err)
	}
	list := func(actor, key string, sentOnly bool) DeliveryView {
		t.Helper()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: map[string]any{"actor": actor, "capability": key, "sent": sentOnly, "limit": 5}})
		if err != nil || result.IsError {
			t.Fatal("list failed", err)
		}
		var page Output[MessagePage]
		encoded, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(encoded, &page); err != nil || len(page.Data.Messages) != 1 {
			t.Fatalf("page: %s %v", encoded, err)
		}
		return page.Data.Messages[0]
	}
	mine := list(from.ID, fromKey, true)
	if len(mine.History) != 2 || mine.History[0]["event"] != "created" || mine.History[1]["event"] != "held" {
		t.Fatalf("the sender's history = %v", mine.History)
	}
	if at, _ := mine.History[0]["at"].(string); !strings.HasSuffix(at, "+02:00") {
		t.Fatalf("the first step has no local time with an offset: %v", mine.History[0])
	}
	if mine.HeldFor != "" {
		t.Fatalf("a message that is still held shows held_for %q", mine.HeldFor)
	}
}

// The history belongs to the view the sender gets; the receiver's view of the
// same message has none.
func TestDeliveryViewHistoryIsForTheSenderOnly(t *testing.T) {
	stored := model.Message{ID: "m", From: "sender", To: "receiver", History: []model.HistoryEntry{{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting}}}
	if theirs := deliveryView(MessageView{ID: stored.ID}, stored, "receiver", nil); len(theirs.History) != 0 || theirs.HeldFor != "" || theirs.State != "" {
		t.Fatalf("the receiver sees the sender's view: %+v", theirs)
	}
	if ours := deliveryView(MessageView{ID: stored.ID}, stored, "sender", nil); len(ours.History) != 1 {
		t.Fatalf("the sender does not see the history: %+v", ours)
	}
}

// The sender's view of a message that waited for a permission prompt shows how
// long it waited, measured from the first hold to the release.
func TestDeliveryViewShowsHowLongAMessageWasHeld(t *testing.T) {
	msg := model.Message{ID: "m", From: "sender", To: "receiver", Status: model.StatusSubmitted, History: []model.HistoryEntry{
		{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting},
		{At: "2026-11-28T10:00:01Z", Status: model.StatusApprovalBlocked, Held: true},
		{At: "2026-11-28T11:00:01Z", Status: model.StatusApprovalBlocked, Held: true},
		{At: "2026-11-28T12:00:01Z", Status: model.StatusAttempting},
		{At: "2026-11-28T12:00:02Z", Status: model.StatusSubmitted},
	}}
	if view := deliveryView(MessageView{ID: msg.ID}, msg, "sender", nil); view.HeldFor != "2 h" || len(view.History) != 5 {
		t.Fatalf("held_for = %q, history %d entries", view.HeldFor, len(view.History))
	}
	if view := deliveryView(MessageView{ID: msg.ID}, msg, "receiver", nil); view.HeldFor != "" {
		t.Fatalf("the receiver sees held_for %q", view.HeldFor)
	}
}

// A history step is an object with exactly the keys at and event, and the
// result may grow: the advertised schema lets a step carry more keys, and a
// step with one more key still decodes.
func TestHistoryStepHasTwoKeysAndCanGrow(t *testing.T) {
	msg := model.Message{From: "sender", To: "receiver", History: []model.HistoryEntry{{At: "2026-11-28T10:00:00Z", Status: model.StatusAttempting}}}
	steps := historyObjects(msg)
	if len(steps) != 1 || len(steps[0]) != 2 || steps[0]["event"] != "created" || steps[0]["at"] == "" {
		t.Fatalf("a step is %v, want exactly at and event", steps)
	}
	var view DeliveryView
	grown := `{"id":"m","history":[{"at":"2026-11-28T12:00:00+02:00","event":"released","by":"owner"}]}`
	if err := json.Unmarshal([]byte(grown), &view); err != nil || len(view.History) != 1 || view.History[0]["by"] != "owner" || view.History[0]["event"] != "released" {
		t.Fatalf("a step with an extra key did not decode: %+v, %v", view.History, err)
	}
	client, ctx := testClient(t, &bus.Service{})
	tools, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "list_messages" {
			continue
		}
		schema, _ := json.Marshal(tool.OutputSchema)
		if !strings.Contains(string(schema), `"history":{"items":{"additionalProperties":true,"type":"object"}`) {
			t.Fatalf("the history items no longer accept more keys: %s", schema)
		}
		return
	}
	t.Fatal("list_messages is not advertised")
}
