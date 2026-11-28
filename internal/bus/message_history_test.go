package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// historyOf returns the stored statuses and a mark for each acknowledged entry.
func historyOf(t *testing.T, store Store, id string) []string {
	t.Helper()
	stored, err := store.message(id)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(stored.History))
	for _, entry := range stored.History {
		text := string(entry.Status)
		if entry.Held {
			text += "+held"
		}
		if entry.Acknowledged {
			text += "+acknowledged"
		}
		got = append(got, text)
	}
	return got
}

func requireHistory(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("history = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("history = %v, want %v", got, want)
		}
	}
}

func TestStoredMessageHistoryFollowsSendAndAcknowledgement(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, fromKey, to, toKey := registerPair(t, store, "codex", "cursor")
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.Receipt{Status: model.StatusSubmitted}
	}
	sent, err := service.Send(context.Background(), SendRequest{Actor: from.ID, Capability: fromKey, To: to.ID, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, sent.ID), "attempting", "pending_next_activity")
	stored, _ := store.message(sent.ID)
	if stored.History[0].At != stored.CreatedAt {
		t.Fatalf("first entry at %q, message created at %q", stored.History[0].At, stored.CreatedAt)
	}
	if _, err := store.Ack(to.ID, toKey, sent.ID); err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, sent.ID), "attempting", "pending_next_activity", "pending_next_activity+acknowledged")
	if _, err := store.Ack(to.ID, toKey, sent.ID); err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, sent.ID), "attempting", "pending_next_activity", "pending_next_activity+acknowledged")
}

func TestStoredMessageHistoryRecordsAReplyAcknowledgement(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, _, to, toKey := registerPair(t, store, "codex", "cursor")
	parent := model.Message{ID: newID(), From: from.ID, To: to.ID, Body: "ping", Status: model.StatusSubmitted, TargetGeneration: to.Generation, History: model.OpenHistory("2026-01-01T00:00:00.000000000Z")}
	if err := store.saveMessage(parent); err != nil {
		t.Fatal(err)
	}
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.Receipt{Status: model.StatusSubmitted}
	}
	if _, err := service.Reply(context.Background(), ReplyRequest{Actor: to.ID, Capability: toKey, MessageID: parent.ID, Body: "pong"}); err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, parent.ID), "attempting", "submitted+acknowledged")
}

func TestStoredMessageWithoutHistoryStaysWithoutIt(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, _, to, toKey := registerPair(t, store, "codex", "cursor")
	old := model.Message{ID: newID(), From: from.ID, To: to.ID, Body: "ping", Status: model.StatusSubmitted, TargetGeneration: to.Generation}
	if err := store.saveMessage(old); err != nil {
		t.Fatal(err)
	}
	if got := historyOf(t, store, old.ID); len(got) != 0 {
		t.Fatalf("an older record shows history %v", got)
	}
	if _, err := store.Ack(to.ID, toKey, old.ID); err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, old.ID), "submitted+acknowledged")
}

func TestStoredMessageHistoryShowsHeldAndReleased(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, fromKey, to, _ := registerPair(t, store, "codex", "cursor")
	if err := store.Update(to.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	sent, err := service.Send(context.Background(), SendRequest{Actor: from.ID, Capability: fromKey, To: to.ID, Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, sent.ID), "attempting", "not_sent_pending_approval+held")
	if err := store.Update(to.ID, model.StateReady, false); err != nil {
		t.Fatal(err)
	}
	if err := service.releaseApprovalQueue(context.Background(), to.ID); err != nil {
		t.Fatal(err)
	}
	requireHistory(t, historyOf(t, store, sent.ID), "attempting", "not_sent_pending_approval+held", "pending_next_activity")
}

func TestStoredPluginMessageStartsItsHistory(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	_, _, target, _ := registerPair(t, store, "codex", "cursor")
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.Receipt{Status: model.StatusSubmitted}
	}
	service.PluginSend = func(JournalView, string, string, string, string, string) (func() error, string, error) {
		return func() error { return nil }, "revision", nil
	}
	sent, err := service.SendFromPlugin(context.Background(), PluginSendRequest{
		Installation: "6f1c2b0e-3d4a-4b5c-8d6e-7f8091a2b3c4", Name: "tool", ClientMessageID: "one", To: target.ID, Body: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := store.message(sent.ID)
	if err != nil || len(stored.History) == 0 || stored.History[0].Status != model.StatusAttempting || stored.History[0].At != stored.CreatedAt {
		t.Fatalf("a plugin message starts its history: %+v %v", stored.History, err)
	}
}

func TestNoticeStartsItsHistory(t *testing.T) {
	service := newTestService(t)
	watcher, key, target, _ := registerPair(t, service.Store, "codex", "claude")
	var delivered []model.Message
	service.Deliver = func(_ context.Context, msg model.Message, _ model.Session) model.Receipt {
		delivered = append(delivered, msg)
		return model.NewReceipt(model.StatusSubmitted)
	}
	if _, err := service.Watch(watcher.ID, key, target.ID); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"session_id": strings.TrimPrefix(target.ID, "claude:"), "hook_event_name": "Stop", "last_assistant_message": "done"})
	if err := service.Hook(t.Context(), "claude", bytes.NewReader(input), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || len(delivered[0].History) != 1 || delivered[0].History[0].Status != model.StatusAttempting || delivered[0].History[0].At != delivered[0].CreatedAt {
		t.Fatalf("a notice starts its history: %+v", delivered)
	}
	requireHistory(t, historyOf(t, service.Store, delivered[0].ID), "attempting", "submitted")
}
