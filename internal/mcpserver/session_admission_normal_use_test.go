package mcpserver

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func normalMCPHook(t *testing.T, b *admissionMCP, target model.Session, event, tool string) string {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", target.NativeID)
	t.Setenv("GROK_HOOK_EVENT", strings.ToLower(event))
	raw, err := json.Marshal(map[string]any{"hook_event_name": event, "session_id": target.NativeID, "cwd": "/fixture", "tool_name": tool, "session_title": "normal-mcp"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := b.service.Hook(t.Context(), "grok", bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
func normalMCPReceipt(t *testing.T, client *mcp.ClientSession, tool string, args map[string]any) DeliveryReceipt {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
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
	if result.IsError || out.Error != nil || out.Data.ID == "" {
		t.Fatalf("normal %s refused: %+v", tool, out.Error)
	}
	return out.Data
}
func TestAdmissionNormalMCPReplyPluginAndNamesAcrossKeyClaim(t *testing.T) {
	for _, claim := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_key", true: "after_key"}[claim], func(t *testing.T) {
			b := newAdmissionMCP(t)
			caller, callerKey := b.chat(t)
			target, targetKey := b.chat(t)
			client, _ := fakeClient(t, b.service)
			listAgents(t, b.service, map[string]any{"actor": caller.ID, "capability": callerKey})
			normalMCPHook(t, b, target, "UserPromptSubmit", "")
			parent := normalMCPReceipt(t, client, "send_message", map[string]any{"actor": target.ID, "capability": targetKey, "to": caller.ID, "message_id": model.NewUUID(), "body": "please reply"})
			if claim {
				normalMCPClaim(t, b, client, caller, callerKey, target)
			}
			for _, to := range []string{target.ID, "normal-mcp", "grok:normal-mcp"} {
				normalMCPReceipt(t, client, "send_message", map[string]any{"actor": caller.ID, "capability": callerKey, "to": to, "message_id": model.NewUUID(), "body": "normal route"})
			}
			normalMCPReceipt(t, client, "reply_message", map[string]any{"actor": caller.ID, "capability": callerKey, "message_id": parent.ID, "body": "normal reply"})
			normalMCPPlugin(t, b, target)
		})
	}
}
func normalMCPClaim(t *testing.T, b *admissionMCP, client *mcp.ClientSession, caller model.Session, key string, target model.Session) {
	t.Helper()
	first := normalMCPReceipt(t, client, "send_message", map[string]any{"actor": caller.ID, "capability": key, "to": target.ID, "message_id": model.NewUUID(), "body": "claim on ordinary delivery"})
	out := normalMCPHook(t, b, target, "PostToolUse", "read_file")
	if !strings.Contains(out, first.ID) || !regexp.MustCompile(`(?:private key|private capability) is [0-9a-f-]{72}`).MatchString(out) {
		t.Fatal("real hook missed first delivery or key claim")
	}
}
func normalMCPPlugin(t *testing.T, b *admissionMCP, target model.Session) {
	t.Helper()
	count := 0
	b.service.PluginSend = func(bus.JournalView, string, string, string, string, string) (func() error, string, error) {
		return func() error { count++; return nil }, "normal-binding", nil
	}
	msg, err := b.service.SendFromPlugin(t.Context(), bus.PluginSendRequest{Installation: model.NewUUID(), Name: "normal-plugin", ClientMessageID: "normal", To: target.ID, Body: "plugin normal path"})
	if err != nil || msg.ID == "" || count != 1 {
		t.Fatal("normal plugin ingress refused", err, count)
	}
}
func TestAdmissionNormalHeldNameRefusesWithoutReservation(t *testing.T) {
	b := newAdmissionMCP(t)
	target, key := b.chat(t)
	normalMCPHook(t, b, target, "UserPromptSubmit", "")
	caller, callerKey := b.chat(t)
	client, ctx := fakeClient(t, b.service)
	// Restore the caller before taking the no-write baseline. Target stays held.
	listAgents(t, b.service, map[string]any{"actor": caller.ID, "capability": callerKey})
	before := correctionMCPHolds(t, b.service.Store.Dir())
	id := model.NewUUID()
	failed, out := admissionMCPCall(t, client, ctx, map[string]any{"actor": caller.ID, "capability": callerKey, "to": "normal-mcp", "message_id": id, "body": "held name"})
	if !failed || out.Error == nil || out.Error.Message != admissionRefusal {
		t.Fatal("held name accepted", out.Error)
	}
	correctionMCPUnchanged(t, before, correctionMCPHolds(t, b.service.Store.Dir()))
	if _, err := os.Stat(b.service.Store.Dir() + "/messages/" + id + ".json"); !os.IsNotExist(err) {
		t.Fatal("held named send created a message", err)
	}
	// A wrong key does not restore the target through a failed authenticated call.
	if err := b.service.ObserveActivity(target.ID, key+"wrong"); err == nil {
		t.Fatal("wrong key authenticated")
	}
}
