package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestMCPGeneratedSendIDReplyCorrelationAndSentReceipts(t *testing.T) {
	for _, variable := range []string{"CODEX_HOME", "CURSOR_CONFIG_DIR"} {
		t.Setenv(variable, t.TempDir())
	}
	service := newTestService(t)
	store := service.Store
	from, key, to, toKey := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000011", "codex", "00000000-0000-4000-8000-000000000012")
	if err := store.Update(to.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	calls := 0
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		calls++
		return model.NewReceipt(model.StatusSubmitted)
	}
	client, ctx := testClient(t, service)
	call := func(name string, args map[string]any, out any) []byte {
		t.Helper()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s failed: %+v %v", name, result, err)
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(encoded, out); err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	args := map[string]any{"actor": from.ID, "capability": key, "to": to.ID, "body": "review"}
	var first Output[MessageReceipt]
	call("send_message", args, &first)
	if _, err := model.UUID(first.Data.ID); err != nil || !strings.Contains(first.Data.Note, "next turn") {
		t.Fatal("missing generated ID or busy timing", err)
	}
	args["message_id"] = first.Data.ID
	var retry Output[MessageReceipt]
	call("send_message", args, &retry)
	if retry.Data.ID != first.Data.ID || calls != 1 {
		t.Fatal("retry submitted another message")
	}
	var reply Output[MessageReceipt]
	replyArgs := map[string]any{"actor": to.ID, "capability": toKey, "message_id": first.Data.ID, "body": "reviewed"}
	call("reply_message", replyArgs, &reply)
	const replyNote = "The chat has no active listener. The message waits for its next step."
	if reply.Data.ID == "" || reply.Data.ID == first.Data.ID || reply.Data.Note != replyNote {
		t.Fatalf("reply lost generated identity or the listener note: %q", reply.Data.Note)
	}
	var repeated Output[MessageReceipt]
	call("reply_message", replyArgs, &repeated)
	if repeated.Data.ID != reply.Data.ID {
		t.Fatal("reply retry lost its deterministic identity")
	}
	var sent Output[MessagePage]
	history := call("list_messages", map[string]any{"actor": from.ID, "capability": key, "sent": true}, &sent)
	assertNoRawHistoryStatus(t, history)
	if len(sent.Data.Messages) != 1 || sent.Data.Messages[0].ID != first.Data.ID || sent.Data.Messages[0].AcknowledgedAt == "" || sent.Data.Messages[0].State != stateRead || !sent.Data.Messages[0].BodyOmitted {
		t.Fatal("sent history lost direction/state/ack or repeated the body")
	}
	call("list_messages", map[string]any{"actor": from.ID, "capability": key, "sent": true, "to": to.ID, "preview": true}, &sent)
	if len(sent.Data.Messages) != 1 || sent.Data.Messages[0].Preview != "review" || sent.Data.Messages[0].Body != "" || !sent.Data.Messages[0].BodyOmitted {
		t.Fatal("sent preview/filter arguments did not reach the response view")
	}
	call("list_messages", map[string]any{"actor": from.ID, "capability": key, "sent": true, "to": from.ID, "preview": true}, &sent)
	if len(sent.Data.Messages) != 0 {
		t.Fatal("MCP recipient filter returned another recipient")
	}
}

func assertNoRawHistoryStatus(t *testing.T, history []byte) {
	t.Helper()
	if bytes.Contains(history, []byte(`"status"`)) {
		t.Fatalf("sent history exposed raw status: %s", history)
	}
}

func TestReceiptNotesNeverPromiseRefusedOrUnconfirmedDelivery(t *testing.T) {
	queued, err := messageReceipt(model.Message{Status: model.StatusApprovalBlocked, Held: true}, nil, codexNotes)
	if err != nil || queued.Note != "Queued until the target's permission prompt is answered." {
		t.Fatal("a queued approval message was described as refused")
	}
	acknowledged, err := messageReceipt(model.Message{Status: model.StatusPendingActivity, AcknowledgedAt: "2026-11-01T00:00:00Z"}, nil, codexNotes)
	if err != nil || !acknowledged.Acknowledged || acknowledged.Note != "" {
		t.Fatal("an acknowledged message was still described as deferred")
	}
	for _, test := range []struct {
		status model.DeliveryStatus
		timing model.DeliveryTiming
		want   string
	}{
		{model.StatusApprovalBlocked, "", "Not sent"},
		{model.StatusPendingActivity, "", "the chat's next step"},
		{model.StatusTransportWritten, model.DeliveryBetweenTools, "between tool calls"},
		{model.StatusSubmitted, model.DeliveryNextTurn, "next turn"},
		{model.StatusWakeWritten, model.DeliveryNotification, "native notification"},
		{model.StatusSubmitted, model.DeliveryNextHook, "next hook"},
		{model.StatusNotSent, model.DeliveryNextTurn, ""},
		{model.StatusUnknownTimeout, model.DeliveryNextTurn, ""},
		{model.StatusUnknownWrite, model.DeliveryBetweenTools, ""},
	} {
		receipt, err := messageReceipt(model.Message{Status: test.status, BusyDelivery: test.timing}, nil, codexNotes)
		if err != nil || (test.want == "" && receipt.Note != "") || (test.want != "" && !strings.Contains(receipt.Note, test.want)) {
			t.Fatalf("status=%s timing=%s: note=%q want=%q", test.status, test.timing, receipt.Note, test.want)
		}
	}
}

func TestWaitingReceiptNotes(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	registry := adapters.Builtin()
	const next = "The message waits for the chat's next step."
	const busy = "The chat is busy. The message waits for its next step."
	for _, test := range []struct {
		name, kind     string
		status         model.DeliveryStatus
		wake           model.WakeState
		busy, listener bool
		state          DeliveryState
		note           string
	}{
		{"antigravity idle", "antigravity", model.StatusPendingActivity, model.WakeNextHook, false, false, stateQueued, "The chat cannot be woken while idle. The message waits for its next step."},
		{"antigravity busy", "antigravity", model.StatusPendingActivity, model.WakeNextHook, true, false, stateQueued, busy},
		{"cursor no listener", "cursor", model.StatusPendingActivity, model.WakeNoListener, false, false, stateQueued, "The chat has no active listener. The message waits for its next step."},
		{"cursor busy no listener", "cursor", model.StatusPendingActivity, model.WakeNoListener, true, false, stateQueued, busy},
		{"cursor wake fell back to waiting", "cursor", model.StatusPendingActivity, model.WakeReady, false, true, stateQueued, next},
		{"cursor wake sent", "cursor", model.StatusWakeWritten, "", false, true, stateQueued, "Wake requested. " + next},
		{"cursor busy wake sent", "cursor", model.StatusWakeWritten, "", true, true, stateQueued, "Target busy; native notification delivery."},
		{"cursor wake uncertain", "cursor", model.StatusWakeUncertain, "", false, true, stateUnknown, ""},
		{"claude idle", "claude", model.StatusTransportWritten, "", false, false, stateDelivered, ""},
		{"claude busy", "claude", model.StatusTransportWritten, "", true, false, stateDelivered, "Target busy; delivery between tool calls."},
		{"codex unavailable", "codex", model.StatusNotSent, "", false, false, stateFailed, ""},
		{"codex busy", "codex", model.StatusSubmitted, "", true, false, stateDelivered, "Target busy; delivery at the next turn."},
		{"native wait without wake", "codex", model.StatusPendingActivity, model.WakeUnavailable, false, false, stateQueued, "The chat cannot be woken while idle. The message waits for its next step."},
	} {
		t.Run(test.name, func(t *testing.T) {
			adapter, err := registry.Lookup(test.kind)
			if err != nil {
				t.Fatal(err)
			}
			session := model.Session{}
			if test.listener {
				session.Listener = &model.ListenerLease{}
			}
			message := model.Message{Status: test.status, Wake: test.wake}
			if test.busy {
				message.BusyDelivery = adapter.ReceiveCapabilities(session).BusyDelivery
			}
			got, err := ackReceipt(message, nil, codexNotes)
			if err != nil || got.State != test.state || got.Note != test.note {
				t.Fatalf("state=%q note=%q err=%v, want state=%q note=%q", got.State, got.Note, err, test.state, test.note)
			}
		})
	}
}

func TestStaleBusyReceiptKeepsDecisiveOutcome(t *testing.T) {
	const target = "cursor:00000000-0000-4000-8000-000000000011"
	const plugin = "plugin:00000000-0000-4000-8000-000000000012"
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	service := limitsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{
		{ID: target, State: model.StateBusy, UpdatedAt: old},
		{ID: plugin, State: model.StateBusy, UpdatedAt: old},
	}}, limits: bus.SessionLimits{BusyStaleAfter: time.Minute}}
	for _, test := range []struct {
		name    string
		message model.Message
		state   DeliveryState
		note    string
	}{
		{"held", model.Message{To: target, Status: model.StatusApprovalBlocked, Held: true}, stateQueued, "Queued until the target's permission prompt is answered."},
		{"refused", model.Message{To: target, Status: model.StatusApprovalBlocked}, stateFailed, "Not sent: target awaiting approval; no automatic retry."},
		{"uncertain", model.Message{To: target, Status: model.StatusWakeUncertain}, stateUnknown, ""},
		{"read", model.Message{To: target, Status: model.StatusPendingActivity, AcknowledgedAt: old}, stateRead, ""},
		{"plugin", model.Message{To: plugin, Status: model.StatusSubmitted}, stateQueued, "Stored, not delivered; owner reading is a later command. Not acknowledged."},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := test.message
			message.BusyDelivery = model.DeliveryNextHook
			got, err := sentReceipt(service, toolArgs{})(message, nil)
			if err != nil || got.State != test.state || got.Note != test.note {
				t.Fatalf("state=%q note=%q err=%v, want state=%q note=%q", got.State, got.Note, err, test.state, test.note)
			}
		})
	}
}

func TestStaleBusyPendingReceiptUsesExistingNote(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	previous := clock
	t.Cleanup(func() { clock = previous })
	clock = func() time.Time { return now }
	noWake := false
	row := bus.AgentInfo{ID: "cursor:00000000-0000-4000-8000-000000000011", State: model.StateBusy,
		UpdatedAt: now.Add(-time.Hour).Format(time.RFC3339), IdleWake: &noWake}
	service := limitsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{row}},
		limits: bus.SessionLimits{BusyStaleAfter: time.Minute}}
	message := model.Message{To: row.ID, Status: model.StatusPendingActivity, BusyDelivery: model.DeliveryNextHook}
	got, err := sentReceipt(service, toolArgs{})(message, nil)
	if want := staleBusyNote(row, time.Hour); err != nil || got.State != stateQueued || got.Note != want {
		t.Fatalf("state=%q note=%q err=%v, want queued with note %q", got.State, got.Note, err, want)
	}
}
