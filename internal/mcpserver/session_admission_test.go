package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

const admissionRefusal = "The chat is not available now. Try again after it is used."

type admissionMCP struct {
	service *bus.Service
	rows    []map[string]any
	next    int
}

func newAdmissionMCP(t *testing.T) *admissionMCP {
	t.Helper()
	t.Setenv("GROK_HOME", t.TempDir())
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	return &admissionMCP{service: &bus.Service{Store: bus.StoreAt(filepath.Join(t.TempDir(), "state"), bus.WithRegistry(registry))}}
}
func (b *admissionMCP) chat(t *testing.T) (model.Session, string) {
	t.Helper()
	b.next++
	id := model.DeriveUUID("zal252/mcp-fixture", t.Name(), string(rune('a'+b.next)))
	info, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	b.rows = append(b.rows, map[string]any{"session_id": id, "pid": info.PID, "pid_start": info.Start})
	data, err := json.Marshal(b.rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("GROK_HOME"), "active_sessions.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	v, key, err := b.service.Store.Register("grok", id, "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	return v, key
}
func admissionMCPCall(t *testing.T, client *mcp.ClientSession, ctx context.Context, args map[string]any) (bool, Output[DeliveryReceipt]) {
	t.Helper()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out Output[DeliveryReceipt]
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return result.IsError, out
}

func TestAdmissionMCPRefusalAndAuthenticatedListRestoreOnlyCaller(t *testing.T) {
	b := newAdmissionMCP(t)
	old, key := b.chat(t)
	caller, callerKey := b.chat(t)
	client, ctx := fakeClient(t, b.service)
	id := model.NewUUID()
	args := map[string]any{"actor": caller.ID, "capability": callerKey, "to": old.ID, "body": "boundary answer", "message_id": id}
	failed, out := admissionMCPCall(t, client, ctx, args)
	if !failed || out.Error == nil || out.Error.Code != model.CodeUnavailable || out.Error.Message != admissionRefusal || out.Data.ID != "" {
		t.Fatalf("wrong MCP refusal: %+v error=%+v", out, out.Error)
	}
	invalid, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"actor": old.ID, "capability": key, "unexpected": true}})
	if err != nil || !invalid.IsError {
		t.Fatal("invalid external arguments were accepted", err)
	}
	// An anonymous roster and internal receipt name lookup cannot restore old.
	listAgents(t, b.service, map[string]any{})
	if _, err := b.service.Send(ctx, bus.SendRequest{Actor: caller.ID, Capability: callerKey, To: old.ID, MessageID: id, Body: "boundary answer"}); err == nil {
		t.Fatal("anonymous roster restored old target")
	}
	listAgents(t, b.service, map[string]any{"actor": old.ID, "capability": key})
	failed, out = admissionMCPCall(t, client, ctx, args)
	if failed || out.Error != nil || out.Data.ID != id {
		t.Fatalf("same ID failed after exact list activity: %+v", out)
	}
}

type laterHoldBus struct {
	Bus
	afterSend    func()
	activity     int
	failActivity bool
}

func (b *laterHoldBus) ObserveActivity(actor, key string, attempts ...bus.ActivityAttempt) error {
	b.activity++
	if b.failActivity {
		return model.NewError(model.CodeUnavailable, "activity storage unavailable")
	}
	return b.Bus.ObserveActivity(actor, key, attempts...)
}
func (b *laterHoldBus) Send(ctx context.Context, r bus.SendRequest) (model.Message, error) {
	m, err := b.Bus.Send(ctx, r)
	if err == nil && b.afterSend != nil {
		f := b.afterSend
		b.afterSend = nil
		f()
	}
	return m, err
}

func TestAdmissionMCPReceiptDoesNotClearLaterHoldOrReplaceAcceptedReplay(t *testing.T) {
	b := newAdmissionMCP(t)
	target, targetKey := b.chat(t)
	caller, callerKey := b.chat(t)
	if err := b.service.ObserveActivity(target.ID, targetKey); err != nil {
		t.Fatal(err)
	}
	wrapper := &laterHoldBus{Bus: b.service, afterSend: func() { b.chat(t) }}
	client, ctx := fakeClient(t, wrapper)
	id := model.NewUUID()
	args := map[string]any{"actor": caller.ID, "capability": callerKey, "to": target.ID, "body": "accepted before later hold", "message_id": id}
	failed, out := admissionMCPCall(t, client, ctx, args)
	if failed || out.Error != nil || out.Data.ID != id || wrapper.activity != 1 {
		t.Fatalf("external observation count or acceptance: %+v error=%+v, %d", out, out.Error, wrapper.activity)
	}
	// Send inserted a newer arrival before formatting's DiscoverWithWarnings.
	if _, err := b.service.Send(ctx, bus.SendRequest{Actor: target.ID, Capability: targetKey, To: caller.ID, MessageID: model.NewUUID(), Body: "must refuse"}); err == nil || err.Error() != admissionRefusal {
		t.Fatal("receipt formatting cleared a later caller hold", err)
	}
	wrapper.failActivity = true
	failed, out = admissionMCPCall(t, client, ctx, args)
	if failed || out.Error != nil || out.Data.ID != id || wrapper.activity != 2 {
		t.Fatalf("activity error replaced accepted replay: %+v", out)
	}
}
