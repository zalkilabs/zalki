package bus

import (
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestReplacementHidesEarlierBodiesAndKeepsSenderHistory(t *testing.T) {
	f := newEmitFixture(t)
	first := time.Now()
	delivered := f.queue(t, "already delivered to the first chat", first)
	if out, err := f.store.EmitPending(f.target.ID); err != nil || !strings.Contains(out, delivered.Body) {
		t.Fatalf("first chat did not receive its delivery: %v", err)
	}
	pending := f.queue(t, "pending body of the first chat", first.Add(time.Second))
	if err := f.store.Update(f.target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, pending.ID); got.Status != model.StatusPendingActivity {
		t.Fatal("closing the chat advanced the delivery outcome")
	}
	current, key, err := f.store.Register(f.target.Kind, f.target.NativeID, f.target.CWD, nil)
	if err != nil || current.Generation == f.target.Generation {
		t.Fatalf("replacement registration: %v", err)
	}
	assertOldBodiesUnavailable(t, f, key, pending, delivered)
	query := MessageQuery{Actor: f.sender.ID, Capability: f.key, Sent: true, History: true, IncludeBody: true}
	page, err := inboxReads(f.store).readMessages(query)
	if err != nil || len(page.Messages) != 2 {
		t.Fatalf("sender history without exact ID: %+v, %v", page, err)
	}
	assertReplacedSenderHistory(t, page.Messages, pending, delivered)
	if msg, err := f.store.Ack(f.target.ID, key, pending.ID); err != nil || msg.AcknowledgedAt == "" {
		t.Fatalf("a valid late acknowledgement could not be saved: %v", err)
	}
}

func assertOldBodiesUnavailable(t *testing.T, f emitFixture, key string, old ...model.Message) {
	t.Helper()
	query := MessageQuery{Actor: f.target.ID, Capability: key}
	if batch, err := inboxReads(f.store).readMessages(query); err != nil || len(batch.Messages) != 0 {
		t.Fatalf("replacement inbox: %+v, %v", batch, err)
	}
	query.History, query.IncludeBody = true, true
	batch, err := inboxReads(f.store).readMessages(query)
	if err != nil || len(batch.Messages) != len(old) {
		t.Fatalf("replacement history: %+v, %v", batch, err)
	}
	for _, msg := range batch.Messages {
		if msg.Body != "" {
			t.Fatal("replacement history exposed an earlier body")
		}
	}
	for _, msg := range old {
		query.MessageID = msg.ID
		batch, err := inboxReads(f.store).readMessages(query)
		if model.ErrorCodeOf(err) != model.CodeUnavailable || len(batch.Messages) != 0 {
			t.Fatalf("replacement exact read: %+v, %v", batch, err)
		}
	}
	out, err := f.store.EmitPending(f.target.ID)
	if err != nil || len(emitted(t, out, old)) != 0 {
		t.Fatalf("replacement hook exposed an earlier delivery: %v", err)
	}
}

func assertReplacedSenderHistory(t *testing.T, messages []model.Message, pending, delivered model.Message) {
	t.Helper()
	if got := messages[0]; got.ID != pending.ID || got.Body != pending.Body || got.Status != model.StatusUnknownTimeout ||
		got.Receipt == nil || got.Receipt.Error != model.RestartedChatNote {
		t.Fatalf("sender did not see the uncertain outcome: %+v", got)
	}
	if got := messages[1]; got.ID != delivered.ID || got.Body != delivered.Body || got.Status != model.StatusContextEmitted {
		t.Fatalf("sender lost the previous confirmed delivery: %+v", got)
	}
}
