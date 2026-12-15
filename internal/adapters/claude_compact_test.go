package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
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

// claudeStart runs a SessionStart hook with a source and checks that the start text names the actor
// and holds no capability (a Claude chat is identified by its client and gets none).
func claudeStart(t *testing.T, service *bus.Service, target model.Session, source string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"session_id": target.NativeID, "hook_event_name": "SessionStart", "source": source, "cwd": target.CWD})
	var out bytes.Buffer
	if err := service.Hook(t.Context(), "claude", hookReader("claude", raw), &out); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, target.ID) || strings.Contains(text, "private capability") || regexp.MustCompile(`[a-f0-9-]{60,}`).MatchString(text) {
		t.Fatalf("the Claude startup text is wrong: %q", text)
	}
}

// A compaction keeps the Claude registration: the generation, the message held
// for the permission prompt and its delivery after the prompt is answered. A call
// of the chat is still proven by its client's hook record.
func TestClaudeCompactionKeepsTheGenerationAndHeldMessages(t *testing.T) {
	service, target, msg, calls := claudeHeldFixture(t)
	before := adapterTestSession(t, service.Store, target.ID)
	claudeStart(t, service, target, "compact")
	after := adapterTestSession(t, service.Store, target.ID)
	held := adapterTestMessage(t, service.Store, msg.ID)
	if after.Generation != before.Generation || after.ApprovalHeld != 1 || !held.Held || held.Status == model.StatusNotSent || *calls != 0 {
		t.Fatalf("compaction changed the registration: same generation %v, held count %d, message held %v status %s, calls %d", after.Generation == before.Generation, after.ApprovalHeld, held.Held, held.Status, *calls)
	}
	if err := checkHistoryForQueryTest(service.Store, target.ID, claudeCallProof(t, service.Store, after)); err != nil {
		t.Fatalf("a call proof of the chat does not work after the compaction: %v", err)
	}
	permissionLifecycleHook(t, service, target, "Stop", "")
	permissionLifecycleHook(t, service, target, "Stop", "")
	if saved := adapterTestMessage(t, service.Store, msg.ID); saved.Held || saved.Status != model.StatusSubmitted || *calls != 1 {
		t.Fatalf("the held message was not delivered after compaction: held %v status %s calls %d", saved.Held, saved.Status, *calls)
	}
}

// A start of a known Claude chat whose earlier process is not known to run
// (here the record has no live socket) keeps the registration; a clear, which is
// a new conversation, replaces it and settles the held message as not sent.
func TestClaudeStartsOfAKnownChatKeepTheRegistationButAClearReplacesIt(t *testing.T) {
	for source, keep := range map[string]bool{"startup": true, "resume": true, "": true, "clear": false} {
		t.Run(source, func(t *testing.T) {
			service, target, msg, _ := claudeHeldFixture(t)
			before := adapterTestSession(t, service.Store, target.ID)
			claudeStart(t, service, target, source)
			after := adapterTestSession(t, service.Store, target.ID)
			held := adapterTestMessage(t, service.Store, msg.ID)
			if keep {
				if after.Generation != before.Generation || after.ApprovalHeld != 1 || !held.Held || held.Status == model.StatusNotSent {
					t.Fatalf("source %q lost the registration: same generation %v, held count %d, held %v, status %s", source, after.Generation == before.Generation, after.ApprovalHeld, held.Held, held.Status)
				}
				return
			}
			if after.Generation == before.Generation || after.ApprovalHeld != 0 || held.Held || held.Status != model.StatusNotSent {
				t.Fatalf("source %q kept the registration: same generation %v, held count %d, held %v, status %s", source, after.Generation == before.Generation, after.ApprovalHeld, held.Held, held.Status)
			}
		})
	}
}

// claudeAliveFixture is a Claude chat whose recorded socket is open (the earlier
// process runs) and a message held for its permission prompt. It returns the
// earlier socket's listener so the test can close it.
func claudeAliveFixture(t *testing.T) (service *bus.Service, target model.Session, msg model.Message, earlier io.Closer) {
	t.Helper()
	store, _, _ := codexEndFixture(t, false)
	sender, key := registerAdapterSession(t, store, "codex")
	target, _ = registerAdapterSession(t, store, "claude")
	listener, endpoint := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", target.NativeID)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
	service = &bus.Service{Store: store, Deliver: func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}}
	claudeStart(t, service, target, "startup") // records the open socket
	target = adapterTestSession(t, store, target.ID)
	permissionLifecycleHook(t, service, target, "PermissionRequest", "")
	msg, err := service.Send(t.Context(), bus.SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: model.NewUUID(), Body: "waits for the permission prompt"})
	if err != nil || !msg.IsQueuedForApproval() {
		t.Fatal("the message was not held", msg.Status, err)
	}
	return service, target, msg, listener
}

// A resume while the earlier process of the chat still runs is a second
// incarnation: it replaces the registration. Once that process is gone, the
// same resume keeps it, and a compaction that follows keeps it too.
func TestClaudeResumeKeepsTheRegistrationOnlyWhenTheEarlierProcessIsGone(t *testing.T) {
	service, target, msg, _ := claudeAliveFixture(t)
	_, second := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", second.Path)
	claudeStart(t, service, target, "resume")
	replaced := adapterTestSession(t, service.Store, target.ID)
	if replaced.Generation == target.Generation || adapterTestMessage(t, service.Store, msg.ID).Status != model.StatusNotSent {
		t.Fatal("a resume while the earlier process runs kept the registration")
	}

	service, target, msg, earlier := claudeAliveFixture(t)
	if err := earlier.Close(); err != nil {
		t.Fatal(err)
	}
	_, third := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", third.Path)
	claudeStart(t, service, target, "resume")
	kept := adapterTestSession(t, service.Store, target.ID)
	if kept.Generation != target.Generation || kept.ApprovalHeld != 1 || !adapterTestMessage(t, service.Store, msg.ID).Held {
		t.Fatal("a resume after the earlier process was gone replaced the registration")
	}
	claudeStart(t, service, target, "compact")
	if after := adapterTestSession(t, service.Store, target.ID); after.Generation != target.Generation || after.ApprovalHeld != 1 {
		t.Fatal("the compaction after the resume replaced the registration")
	}
}

// A resume from another profile is another chat for Zalki, even when the
// earlier process is gone: it replaces the registration and does not fail.
func TestClaudeResumeFromAnotherProfileReplacesTheRegistration(t *testing.T) {
	service, target, msg, earlier := claudeAliveFixture(t)
	if err := earlier.Close(); err != nil {
		t.Fatal(err)
	}
	before := adapterTestSession(t, service.Store, target.ID)
	_, endpoint := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
	claudeStart(t, service, target, "resume")
	after := adapterTestSession(t, service.Store, target.ID)
	if after.Generation == before.Generation || adapterTestMessage(t, service.Store, msg.ID).Status != model.StatusNotSent {
		t.Fatalf("a resume from another profile kept the registration: same generation %v (profile before %q, after %q)", after.Generation == before.Generation, before.NativeConfigDir, after.NativeConfigDir)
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
