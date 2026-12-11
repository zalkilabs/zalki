package mcpserver

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func correctionMCPRecord(t *testing.T, root, actor string) (string, map[string]any) {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(root, "admission", "grok-v1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() == "coverage.json" {
			continue
		}
		path := filepath.Join(root, "admission", "grok-v1", file.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]any
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatal(err)
		}
		subject, _ := record["subject"].(map[string]any)
		if subject["actor"] == actor {
			return path, record
		}
	}
	t.Fatal("fixture actor has no admission record", actor)
	return "", nil
}
func correctionMCPGuard(t *testing.T, root string, guard, first, second model.Session) {
	t.Helper()
	path, record := correctionMCPRecord(t, root, guard.ID)
	_, a := correctionMCPRecord(t, root, first.ID)
	_, b := correctionMCPRecord(t, root, second.ID)
	token := model.NewUUID()
	oldBarrier := record["barrier"]
	oldOperation := record["operation"].(map[string]any)["token"]
	record["barrier"], record["available"], record["origin"], record["credential"] = token, false, "", ""
	record["operation"] = map[string]any{"token": token, "kind": "uncertainty", "phase": "protecting", "proposal": strings.Repeat("a", 64), "before": record["checkpoint"], "prior_owner": record["owner"], "next_owner": record["owner"], "scope_all": true, "peers": []any{a["subject"], b["subject"]}}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	pointer := map[string]any{"schema": 1, "subject": record["subject"], "token": token, "kind": "uncertainty", "previous_barrier": oldBarrier, "previous_operation": oldOperation}
	raw, err = json.Marshal(pointer)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "transactions", "grok-admission-v1", token+".pending"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func correctionMCPHolds(t *testing.T, root string) map[string][]byte {
	t.Helper()
	result := map[string][]byte{}
	for _, subdir := range []string{"admission/grok-v1", "transactions/grok-admission-v1"} {
		dir := filepath.Join(root, subdir)
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			path := filepath.Join(dir, file.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			result[path] = raw
		}
	}
	return result
}
func correctionMCPUnchanged(t *testing.T, before, after map[string][]byte) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatal("replay changed admission file membership")
	}
	for path, raw := range before {
		if !bytes.Equal(raw, after[path]) {
			t.Fatal("replay changed another chat's hold or guard", filepath.Base(path))
		}
	}
}

func TestCorrectionR2AcceptedSendAndReplyDoNotRecoverPeers(t *testing.T) {
	for _, reply := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "reply"}[reply], func(t *testing.T) {
			runCorrectionAcceptedReplay(t, reply)
		})
	}
}

func runCorrectionAcceptedReplay(t *testing.T, reply bool) {
	t.Helper()
	b := newAdmissionMCP(t)
	target, targetKey := b.chat(t)
	caller, callerKey := b.chat(t)
	guard, guardKey := b.chat(t)
	for _, auth := range []struct{ actor, key string }{{target.ID, targetKey}, {caller.ID, callerKey}, {guard.ID, guardKey}} {
		if err := b.service.ObserveActivity(auth.actor, auth.key); err != nil {
			t.Fatal(err)
		}
	}
	name := "send_message"
	id := model.NewUUID()
	args := map[string]any{"actor": caller.ID, "capability": callerKey, "to": target.ID, "message_id": id, "body": "same accepted body"}
	if reply {
		parent, err := b.service.Send(t.Context(), bus.SendRequest{Actor: target.ID, Capability: targetKey, To: caller.ID, MessageID: id, Body: "question"})
		if err != nil {
			t.Fatal(err)
		}
		name = "reply_message"
		args = map[string]any{"actor": caller.ID, "capability": callerKey, "message_id": parent.ID, "body": "same accepted body"}
	}
	client, ctx := fakeClient(t, b.service)
	first, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || first.IsError {
		t.Fatal("initial acceptance failed", err, first)
	}
	correctionMCPGuard(t, b.service.Store.Dir(), guard, target, caller)
	before := correctionMCPHolds(t, b.service.Store.Dir())
	again, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || again.IsError {
		t.Fatal("accepted replay lost outcome", err, again)
	}
	correctionMCPUnchanged(t, before, correctionMCPHolds(t, b.service.Store.Dir()))
	// Wrong-key and foreign-content attempts retain the ordinary authentication
	// or conflict result, and cannot mutate any admission evidence either.
	args["capability"] = "wrong-key"
	denied, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || !denied.IsError {
		t.Fatal("replay bypassed authentication", err)
	}
	correctionMCPUnchanged(t, before, correctionMCPHolds(t, b.service.Store.Dir()))
	args["actor"], args["capability"] = target.ID, targetKey
	denied, err = client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || !denied.IsError {
		t.Fatal("foreign ID bypassed ordinary authority checks", err)
	}
	want := model.CodeConflict
	if reply {
		want = model.CodeUnauthorized
	}
	correctionMCPError(t, denied, want)
	correctionMCPUnchanged(t, before, correctionMCPHolds(t, b.service.Store.Dir()))
}

func correctionMCPError(t *testing.T, denied *mcp.CallToolResult, want model.ErrorCode) {
	t.Helper()
	var output Output[DeliveryReceipt]
	raw, _ := json.Marshal(denied.StructuredContent)
	if err := json.Unmarshal(raw, &output); err != nil {
		t.Fatal(err)
	}
	if output.Error == nil || output.Error.Code != want || output.Data.ID != "" {
		t.Fatal("foreign ID returned a receipt or wrong authority result", output.Error)
	}
}
