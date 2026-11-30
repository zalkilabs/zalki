package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// claudeEnvironment gives the hooks the environment of a running Claude Code: the
// session id of the chat and a messaging socket that exists.
func claudeEnvironment(t *testing.T, target model.Session) {
	t.Helper()
	_, endpoint := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", target.NativeID)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
}

// claudeHeldFixture registers a Claude chat with a message held for its open
// permission prompt. calls counts how often a delivery was tried.
func claudeHeldFixture(t *testing.T) (service *bus.Service, target model.Session, msg model.Message, calls *int) {
	t.Helper()
	store, _, _ := codexEndFixture(t, false)
	sender, key := registerAdapterSession(t, store, "codex")
	target, _ = registerAdapterSession(t, store, "claude")
	claudeEnvironment(t, target)
	calls = new(int)
	service = &bus.Service{Store: store, Deliver: func(context.Context, model.Message, model.Session) model.Receipt {
		*calls++
		return model.NewReceipt(model.StatusSubmitted)
	}}
	permissionLifecycleHook(t, service, target, "PermissionRequest", "")
	msg, err := service.Send(t.Context(), bus.SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: model.NewUUID(), Body: "waits for the permission prompt"})
	if err != nil || !msg.IsQueuedForApproval() || *calls != 0 {
		t.Fatal("the message was not held", msg.Held, msg.Status, *calls, err)
	}
	return service, target, msg, calls
}

// claudeStart runs a SessionStart hook with a source and returns the private
// capability of the start text.
func claudeStart(t *testing.T, service *bus.Service, target model.Session, source string) string {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"session_id": target.NativeID, "hook_event_name": "SessionStart", "source": source, "cwd": target.CWD})
	var out bytes.Buffer
	if err := service.Hook(t.Context(), "claude", bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`private capability is ([a-f0-9-]+)\.`).FindStringSubmatch(out.String())
	if len(match) != 2 {
		t.Fatalf("the start gave no private capability: %q", out.String())
	}
	return match[1]
}

// A compaction keeps the Claude registration: the generation, the message held
// for the permission prompt and its delivery after the prompt is answered. The
// capability is still new.
func TestClaudeCompactionKeepsTheGenerationAndHeldMessages(t *testing.T) {
	service, target, msg, calls := claudeHeldFixture(t)
	before := adapterTestSession(t, service.Store, target.ID)
	key := claudeStart(t, service, target, "compact")
	after := adapterTestSession(t, service.Store, target.ID)
	held := adapterTestMessage(t, service.Store, msg.ID)
	if after.Generation != before.Generation || after.ApprovalHeld != 1 || !held.Held || held.Status == model.StatusNotSent || *calls != 0 {
		t.Fatalf("compaction changed the registration: same generation %v, held count %d, message held %v status %s, calls %d", after.Generation == before.Generation, after.ApprovalHeld, held.Held, held.Status, *calls)
	}
	if _, err := service.Store.Messages(target.ID, key); err != nil {
		t.Fatalf("the new capability does not work: %v", err)
	}
	permissionLifecycleHook(t, service, target, "Stop", "")
	permissionLifecycleHook(t, service, target, "Stop", "")
	if saved := adapterTestMessage(t, service.Store, msg.ID); saved.Held || saved.Status != model.StatusSubmitted || *calls != 1 {
		t.Fatalf("the held message was not delivered after compaction: held %v status %s calls %d", saved.Held, saved.Status, *calls)
	}
}

// Every other start of a Claude chat is still a new registration: the held
// message is settled as not sent, as before.
func TestClaudeOtherStartsStillReplaceTheRegistration(t *testing.T) {
	for _, source := range []string{"startup", "resume", "clear", ""} {
		t.Run(source, func(t *testing.T) {
			service, target, msg, _ := claudeHeldFixture(t)
			before := adapterTestSession(t, service.Store, target.ID)
			claudeStart(t, service, target, source)
			after := adapterTestSession(t, service.Store, target.ID)
			held := adapterTestMessage(t, service.Store, msg.ID)
			if after.Generation == before.Generation || after.ApprovalHeld != 0 || held.Held || held.Status != model.StatusNotSent {
				t.Fatalf("source %q kept the registration: same generation %v, held count %d, held %v, status %s", source, after.Generation == before.Generation, after.ApprovalHeld, held.Held, held.Status)
			}
		})
	}
}

// A compaction does not revive a retired Claude registration.
func TestClaudeCompactionDoesNotReviveARetiredRegistration(t *testing.T) {
	store := adapterTestStore(t)
	target, _ := registerAdapterSession(t, store, "claude")
	claudeEnvironment(t, target)
	if err := store.Update(target.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	service := bus.Service{Store: store}
	claudeStart(t, &service, target, "compact")
	if current := adapterTestSession(t, store, target.ID); current.Generation == target.Generation || current.Retired {
		t.Fatal("compaction revived a retired registration")
	}
}
