package bus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
)

func TestAdmissionNestedPointersLeaveLegacyReplyRecoveryIntact(t *testing.T) {
	for _, stage := range []string{"intent", "reservation", "ack", "receipt"} {
		t.Run(stage, func(t *testing.T) { runAdmissionLegacyReplyStage(t, stage) })
	}
}
func runAdmissionLegacyReplyStage(t *testing.T, stage string) {
	t.Helper()
	f := newReplyFixture(t)
	tx := f.intent()
	prepareAdmissionLegacyReplyStage(t, f, tx, stage)
	f.writeIntent(t, tx)
	pointer := writeAdmissionLegacyPointerFixture(t, f.store.Dir())
	before, err := os.ReadFile(pointer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restart(t, f.store).List(); err != nil {
		t.Fatal("legacy recovery failed beside nested pointer", err)
	}
	after, err := os.ReadFile(pointer)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("legacy recovery touched pointer")
	}
	if _, err := os.Stat(f.intentPath()); !os.IsNotExist(err) {
		t.Fatal("real reply intent did not recover", err)
	}
	parent := readJSONFile(t, filepath.Join(f.store.Dir(), "messages", f.parent.ID+".json"))
	if parent["acknowledged_at"] == "" {
		t.Fatal("parent ACK missing")
	}
	calls := f.transport.transportCalls()
	if err := os.WriteFile(pointer, []byte(`{"schema":99}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&bus.Service{Store: restart(t, f.store)}).Reply(context.Background(), bus.ReplyRequest{Actor: f.replier.ID, Capability: f.replier.Key, MessageID: f.parent.ID, Body: "pong"}); err != nil || f.transport.transportCalls() != calls {
		t.Fatal("existing reply outcome replayed transport or parsed unrelated pointer", err)
	}
}
func writeAdmissionLegacyPointerFixture(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, "transactions", "grok-admission-v1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, otherReplyID+".pending")
	p := map[string]any{"schema": 1, "subject": map[string]any{"kind": "grok", "actor": "grok:" + otherReplyID, "native": otherReplyID, "generation": otherReplyID, "profile": ""}, "token": otherReplyID, "kind": "arrival", "absent": true}
	writeJSONFile(t, path, p)
	return path
}

func prepareAdmissionLegacyReplyStage(t *testing.T, f replyFixture, tx map[string]any, stage string) {
	t.Helper()
	path := filepath.Join(f.store.Dir(), "messages", f.reply["id"].(string)+".json")
	if stage == "reservation" || stage == "ack" {
		writeJSONFile(t, path, f.reply)
	}
	if stage == "ack" {
		parent := f.parent
		parent.Acknowledge(tx["acknowledged_at"].(string))
		raw, err := json.Marshal(parent)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.store.Dir(), "messages", parent.ID+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if stage == "receipt" {
		if _, err := (&bus.Service{Store: f.store}).Reply(context.Background(), bus.ReplyRequest{Actor: f.replier.ID, Capability: f.replier.Key, MessageID: f.parent.ID, Body: "pong"}); err != nil {
			t.Fatal(err)
		}
	}
}
