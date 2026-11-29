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
