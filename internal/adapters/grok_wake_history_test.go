package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func historyFile(t *testing.T, b *wakeBed) string {
	t.Helper()
	dir := filepath.Join(b.store.Dir(), "listener-cycles")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("expected one private history for the registered chat", err)
	}
	return filepath.Join(dir, entries[0].Name())
}

func replaceHistory(t *testing.T, b *wakeBed, kind string) {
	t.Helper()
	path := historyFile(t, b)
	if kind == "missing" {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	switch kind {
	case "corrupt":
		data = []byte("{")
	case "foreign binding":
		record["binding"] = strings.Repeat("0", 64)
		data, err = json.Marshal(record)
	case "new version":
		record["version"] = 99
		data, err = json.Marshal(record)
	case "unfenced history":
		record["version"] = 1
		if _, ok := record["lease_id"]; ok {
			record["taken"] = true
		}
		delete(record, "lease_id")
		delete(record, "cycle_id")
		delete(record, "predecessor")
		data, err = json.Marshal(record)
	case "unknown phase":
		record["state"] = map[string]string{"phase": "unknown"}
		data, err = json.Marshal(record)
	default:
		t.Fatal("unknown fixture case")
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLostHistoryAfterRefusalKeepsOrdinaryDelivery(t *testing.T) {
	for _, damage := range []string{"missing", "corrupt", "foreign binding", "new version", "unknown phase", "unfenced history"} {
		t.Run(damage, func(t *testing.T) { checkLostHistoryAfterRefusal(t, damage) })
	}
}

func checkLostHistoryAfterRefusal(t *testing.T, damage string) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	b.tool(grokChat, "PostToolUseFailure", "zalki__listen")
	before := adapterTestSession(t, b.store, b.chat)
	replaceHistory(t, b, damage)
	grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "load"})
	grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "continue"})
	if got := b.tool(grokChat, "PostToolUse", "zalki__list_agents"); got != "" {
		t.Fatal("a repeated lookup restored setup")
	}
	if _, err := b.service.IssueListenNonce(b.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("missing history permitted a new code")
	}
	after := adapterTestSession(t, b.store, b.chat)
	if before.KeyHash != after.KeyHash || before.Generation != after.Generation || after.Listener != nil || !bytes.Equal(before.AdapterState, after.AdapterState) {
		t.Fatal("resuming the existing process changed its identity or lease")
	}
	if listenerHealth(t, b.store, b.chat) != "not_armed" {
		t.Fatal("doctor reported a live helper without a lease")
	}
	msg := b.send("ordinary message")
	if out := b.tool(grokChat, "PostToolUse", "read_file"); strings.Count(out, "[zalki message "+msg.ID+"]") != 1 || strings.Contains(out, "`listen`") {
		t.Fatal("ordinary delivery failed after loss of history")
	}
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("the message or the setup offer repeated")
	}
}

func TestLostHistoryPreservesAnIndependentlyRunningHelper(t *testing.T) {
	for _, damage := range []string{"missing", "corrupt"} {
		t.Run(damage, func(t *testing.T) { checkLostHistoryWithListener(t, damage) })
	}
}

func checkLostHistoryWithListener(t *testing.T, damage string) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	h := b.start(b.code(key))
	b.waitRunning(h)
	before := adapterTestSession(t, b.store, b.chat)
	replaceHistory(t, b, damage)
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("the live helper received a second offer")
	}
	if _, err := b.service.IssueListenNonce(b.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("the running helper could be replaced")
	}
	after := adapterTestSession(t, b.store, b.chat)
	if listenerHealth(t, b.store, b.chat) != "running" || !reflect.DeepEqual(before.Listener, after.Listener) {
		t.Fatal("doctor or the stored lease lost the active helper")
	}
	grokEvent(t, b.store, grokChat, "Stop", nil)
	msg := b.send("still here")
	if msg.Status != model.StatusWakeWritten || !strings.Contains(b.end(h, "original helper"), "message is waiting") {
		t.Fatal("the original helper did not deliver its notice")
	}
	if out := b.tool(grokChat, "PostToolUse", "zalki__list_messages"); strings.Count(out, "[zalki message "+msg.ID+"]") != 1 {
		t.Fatal("the original message was not delivered exactly once")
	}
	if _, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: msg.ID, Body: "received"}); err != nil {
		t.Fatal(err)
	}
	if out := b.tool(grokChat, "PostToolUse", "zalki__reply_message"); out != "" {
		t.Fatal("completing an independently running helper recreated permission to re-arm")
	}
}

func TestTypedRepairAfterHistoryLossRequiresTheConnectExchange(t *testing.T) {
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	oldKey := b.firstKey()
	replaceHistory(t, b, "missing")
	grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
	if _, err := b.service.IssueListenNonce(b.chat, oldKey); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("manual repair gave automatic listen a code")
	}
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("manual repair produced an ordinary offer")
	}
	key, code := b.keyAndCode(b.connect())
	if key == oldKey {
		t.Fatal("the typed repair did not perform the existing identity repair")
	}
	h := b.start(code)
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	msg := b.send("message after repair")
	b.end(h, "repaired helper")
	b.tool(grokChat, "PostToolUse", "zalki__list_messages")
	if _, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: msg.ID, Body: "received"}); err != nil {
		t.Fatal(err)
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "zalki__reply_message"), false)
}

func TestLoadInANewClientProcessGetsOneFreshOffer(t *testing.T) {
	t.Run("known prior history", func(t *testing.T) { checkOfferInNewProcess(t, false) })
	t.Run("missing prior history", func(t *testing.T) { checkOfferInNewProcess(t, true) })
}

func checkOfferInNewProcess(t *testing.T, missing bool) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	b.tool(grokChat, "PostToolUseFailure", "zalki__listen")
	if missing {
		replaceHistory(t, b, "missing")
	}
	before := adapterTestSession(t, b.store, b.chat)
	pid := loadInAnotherGrokProcess(t, b)
	after := adapterTestSession(t, b.store, b.chat)
	if before.Generation != after.Generation || before.KeyHash != after.KeyHash || after.Owner == nil || after.Owner.PID != pid {
		t.Fatal("the resume did not preserve identity under the new process")
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "load"})
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("a second load of the same process repeated the offer")
	}
	b.code(key)
}

func loadInAnotherGrokProcess(t *testing.T, b *wakeBed) int {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	proc := exec.CommandContext(ctx, "sleep", "120")
	if err := proc.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = proc.Wait() })
	rows, err := json.Marshal([]map[string]any{{"session_id": grokChat, "pid": proc.Process.Pid, "cwd": "/workspace"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("GROK_HOME"), "active_sessions.json"), rows, 0600); err != nil {
		t.Fatal(err)
	}
	grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "load"})
	return proc.Process.Pid
}

func TestChangedProcessPreservesUnknownHistoryThroughFallbackAndTypedRepair(t *testing.T) {
	for _, damage := range []string{"unknown phase", "corrupt", "new version", "foreign binding", "unfenced history"} {
		t.Run(damage, func(t *testing.T) {
			b := newWakeBed(t, grokChat)
			grokEvent(t, b.store, grokChat, "SessionStart", nil)
			b.firstKey()
			replaceHistory(t, b, damage)
			path := historyFile(t, b)
			before := readHistoryBytes(t, path)
			pid := loadInAnotherGrokProcess(t, b)
			v := adapterTestSession(t, b.store, b.chat)
			if v.Owner == nil || v.Owner.PID != pid || !bytes.Equal(before, readHistoryBytes(t, path)) {
				t.Fatal("a verified process change replaced the unknown history")
			}
			if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
				t.Fatal("the new process made an automatic offer")
			}
			msg := b.send("queued during the upgrade")
			if out := b.tool(grokChat, "PostToolUse", "read_file"); strings.Count(out, "[zalki message "+msg.ID+"]") != 1 || strings.Contains(out, "`listen`") {
				t.Fatal("ordinary delivery did not preserve the queued message")
			}
			grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
			_, code := b.keyAndCode(b.connect())
			h := b.start(code)
			b.waitRunning(h)
			grokEvent(t, b.store, grokChat, "Stop", nil)
			if b.send("after typed repair").Status != model.StatusWakeWritten {
				t.Fatal("the repaired helper did not receive the later idle message")
			}
			b.end(h, "repaired helper")
		})
	}
}

func readHistoryBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
