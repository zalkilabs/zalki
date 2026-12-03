package bus

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestAddressThatStartsAnIDNamesTheCompleteID(t *testing.T) {
	store := fixtureStore(t)
	target, _ := register(t, store, "codex")
	start := strings.TrimSuffix(target.ID, target.ID[len(target.ID)-3:])
	_, err := store.resolve(start)
	if err == nil || model.ErrorCodeOf(err) != model.CodeUnavailable || !strings.Contains(err.Error(), "it is the start of the ID "+target.ID+"; use the complete kind:UUID") {
		t.Fatalf("live session: %v", err)
	}
	if err := store.Update(target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	_, err = store.resolve(start)
	if err == nil || !strings.Contains(err.Error(), "the ID of a retired session ("+target.ID+"), which takes no messages") {
		t.Fatalf("retired session: %v", err)
	}
}

func TestAddressThatStartsSeveralIDsAsksForTheCompleteID(t *testing.T) {
	sessions := []model.Session{{ID: "codex:aaaa0001"}, {ID: "codex:aaaa0002"}, {ID: "claude:aaaa0003"}}
	starts := idsStartingWith("codex:aaaa", sessions)
	if len(starts) != 2 {
		t.Fatalf("starts = %+v", starts)
	}
	if got := startOfIDHint(starts); got != "it looks like the start of an ID, so use the complete kind:UUID from list_agents" {
		t.Fatalf("hint = %q", got)
	}
	for _, text := range []string{"codex:aaa", "reviewer", "codex:aaaa0001", "codex:zzzz"} {
		if got := idsStartingWith(text, sessions); len(got) != 0 {
			t.Fatalf("%q matched %+v", text, got)
		}
	}
}

func TestFullApprovalQueueNamesTheSessionAndTheStart(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, key, target, _ := registerPair(t, store, "codex", "cursor")
	if err := store.hookName(target.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(target.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	var lastErr error
	for i := range approvalQueueCap + 1 {
		_, lastErr = service.Send(t.Context(), SendRequest{Actor: from.ID, Capability: key, To: target.ID, Body: "message " + string(rune('a'+i))})
	}
	if lastErr == nil || model.ErrorCodeOf(lastErr) != model.CodeUnavailable {
		t.Fatalf("the ninth message must be refused: %v", lastErr)
	}
	text := lastErr.Error()
	if !strings.Contains(text, "too many messages (8) are waiting for reviewer's permission prompt (since 20") || !strings.HasSuffix(text, "Z). Ask its owner to answer the prompt, or send to another session.") {
		t.Fatalf("full queue text: %s", text)
	}
}

// saveOpenMessages stores count messages that wait for hook delivery, so the
// journal has that many open messages.
func saveOpenMessages(t *testing.T, store Store, from, to model.Session, count int) {
	t.Helper()
	for range count {
		msg := model.Message{Schema: recordSchema, ID: newID(), From: from.ID, To: to.ID, Body: "open", TargetGeneration: to.Generation,
			CreatedAt: model.Timestamp(), Status: model.StatusPendingActivity}
		if err := store.saveMessage(msg); err != nil {
			t.Fatal(err)
		}
	}
}

// fullQueueSetup fills the queue of a named target in the approval state.
func fullQueueSetup(t *testing.T) (Service, model.Session, string, model.Session) {
	t.Helper()
	service := newTestService(t)
	store := service.Store
	from, key, target, _ := registerPair(t, store, "codex", "cursor")
	other, _ := register(t, store, "cursor")
	if err := store.hookName(target.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(target.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	for range approvalQueueCap {
		if _, err := service.Send(t.Context(), SendRequest{Actor: from.ID, Capability: key, To: target.ID, Body: "held"}); err != nil {
			t.Fatal(err)
		}
	}
	return service, from, key, other
}

// The refusal reads every open message to name the time of the oldest hold. With
// more than fullQueueScanLimit open messages it names no time and reads none.
func TestFullQueueRefusalReadsOpenMessagesOnlyUpToTheLimit(t *testing.T) {
	service, from, key, other := fullQueueSetup(t)
	refuse := func() string {
		t.Helper()
		_, err := service.Send(t.Context(), SendRequest{Actor: from.ID, Capability: key, To: "reviewer", Body: "one too many"})
		if err == nil || model.ErrorCodeOf(err) != model.CodeUnavailable {
			t.Fatalf("the queue is full and the send was not refused: %v", err)
		}
		return err.Error()
	}
	if text := refuse(); !strings.Contains(text, "(since 20") {
		t.Fatalf("a few open messages: the refusal names no time: %s", text)
	}
	saveOpenMessages(t, service.Store, from, other, fullQueueScanLimit)
	text := refuse()
	if strings.Contains(text, "(since") || !strings.Contains(text, "too many messages (8) are waiting for reviewer's permission prompt. Ask its owner") {
		t.Fatalf("many open messages: %s", text)
	}
}
