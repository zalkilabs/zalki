package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestConcurrentIdempotencyAcrossStoreInstances(t *testing.T) {
	store := fixtureStore(t)
	sender, key, target, _ := registerPair(t, store, "cursor", "codex")
	id := newID()
	var calls atomic.Int32
	var wg sync.WaitGroup
	errors := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			service := Service{Store: Store{dir: store.dir, registry: testRegistry()}, Deliver: func(context.Context, model.Message, model.Session) model.Receipt {
				calls.Add(1)
				return model.Receipt{Status: "submitted"}
			}}
			_, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "same body"})
			errors <- err
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("delivered %d times", calls.Load())
	}
}

func TestCapabilityScopeReplayAndCrashUncertainty(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	sender, key, target, _ := registerPair(t, store, "cursor", "codex")
	calls := 0
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		calls++
		return model.Receipt{Status: "unknown_after_timeout"}
	}
	id := newID()
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: "wrong", To: target.ID, MessageID: id, Body: "test"}); err == nil {
		t.Fatal("accepted wrong capability")
	}
	msg, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "test"})
	if err != nil || msg.Status != "unknown_after_timeout" {
		t.Fatalf("%+v %v", msg, err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "changed"}); err == nil {
		t.Fatal("accepted changed replay")
	}
	crashID := newID()
	if _, _, fresh, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: crashID, Body: "crash"}); err != nil || !fresh {
		t.Fatal(err)
	}
	msg, err = service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: crashID, Body: "crash"})
	if err != nil || msg.Status != "attempting" {
		t.Fatalf("lost crash uncertainty: %+v %v", msg, err)
	}
	if calls != 1 {
		t.Fatalf("retried an uncertain delivery: %d", calls)
	}
}

func TestRecipientAckRaceAndReplyScope(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	sender, key, target, targetKey := registerPair(t, store, "cursor", "codex")
	third, thirdKey := register(t, store, "codex")
	id := newID()
	service.Deliver = func(_ context.Context, msg model.Message, _ model.Session) model.Receipt {
		if _, err := store.Ack(third.ID, thirdKey, msg.ID); err == nil {
			t.Error("third-party ACK accepted")
		}
		if _, err := store.Ack(target.ID, targetKey, msg.ID); err != nil {
			t.Error(err)
		}
		return model.Receipt{Status: "submitted"}
	}
	msg, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "hello"})
	if err != nil || msg.AcknowledgedAt == "" {
		t.Fatalf("ACK racing with receipt was lost: %+v %v", msg, err)
	}
	if _, _, _, err := store.ReserveMessage(SendRequest{Actor: third.ID, Capability: thirdKey, To: sender.ID, MessageID: newID(), Body: "reply", ReplyTo: id}); err == nil {
		t.Fatal("third party replied to someone else's request")
	}
	if _, _, fresh, err := store.ReserveMessage(SendRequest{Actor: target.ID, Capability: targetKey, To: sender.ID, MessageID: newID(), Body: "reply", ReplyTo: id}); err != nil || !fresh {
		t.Fatal(err)
	}
}

func TestApprovalAndRetirementPreventTransport(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	sender, key, target, targetKey := registerPair(t, store, "cursor", "codex")
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		t.Fatal("transport used while blocked")
		return model.Receipt{}
	}
	if err := store.Update(target.ID, "approval", false); err != nil {
		t.Fatal(err)
	}
	id := newID()
	msg, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "test"})
	if err != nil || msg.Status != model.StatusApprovalBlocked {
		t.Fatalf("%+v %v", msg, err)
	}
	if _, err := store.Ack(target.ID, targetKey, id); err == nil {
		t.Fatal("ACK accepted for unsent message")
	}
	if err := store.Update(target.ID, "ready", false); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: id, Body: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(target.ID, "retired", true); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: newID(), Body: "test"}); err == nil {
		t.Fatal("sent to retired session")
	}
	sessions, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].KeyHash != "" {
		t.Fatalf("retired session or secret leaked: %+v", sessions)
	}
}

func TestClaudeTransportEnabledByDefault(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	sender, key, target, _ := registerPair(t, store, "codex", "claude")
	delivered := false
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		delivered = true
		return model.Receipt{Status: model.StatusTransportWritten}
	}
	msg, err := service.Send(context.Background(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: newID(), Body: "test"})
	if err != nil || msg.Status != model.StatusTransportWritten || !delivered {
		t.Fatalf("Claude was not enabled by default: %+v %v", msg, err)
	}
}

func TestCursorPromptReactivatesResumedConversation(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	target, key := register(t, store, "cursor")

	callHook := func(id, event string) {
		t.Helper()
		input, _ := json.Marshal(map[string]any{
			"conversation_id": strings.TrimPrefix(id, "cursor:"),
			"hook_event_name": event, "status": "completed",
		})
		var out bytes.Buffer
		if err := service.Hook(t.Context(), "cursor", bytes.NewReader(input), &out); err != nil {
			t.Fatal(err)
		}
		if event == "beforeSubmitPrompt" {
			if strings.TrimSpace(out.String()) != `{"continue":true}` {
				t.Fatal("prompt response included private context or a follow-up")
			}
			return
		}
		if out.Len() != 0 {
			t.Fatal("unexpected context or automatic follow-up")
		}
	}
	callHook(target.ID, "sessionEnd")
	callHook(target.ID, "postToolUse")
	callHook(target.ID, "stop")
	if sessions, err := store.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("background lifecycle events revived a closed session: %+v %v", sessions, err)
	}
	callHook(target.ID, "beforeSubmitPrompt")
	sessions, err := store.List()
	if err != nil || len(sessions) != 1 || sessions[0].ID != target.ID || sessions[0].Generation != target.Generation || sessions[0].State != "busy" {
		t.Fatalf("resumed conversation identity was not retained: %+v %v", sessions, err)
	}
	if _, err := historyForQueryTest(store, target.ID, key); err != nil {
		t.Fatalf("resumed conversation lost its original capability: %v", err)
	}
	callHook("cursor:"+newID(), "beforeSubmitPrompt")
	if sessions, err := store.List(); err != nil || len(sessions) != 1 {
		t.Fatalf("prompt registered an unknown conversation: %+v %v", sessions, err)
	}
}

// The paths sit in the private socket directory and the link points to a live
// socket, so only the file-type and no-symlink checks can refuse them.
func TestEndpointRejectsFilesAndSymlinks(t *testing.T) {
	socket := listenSocket(t)
	dir := filepath.Dir(socket.Path)
	path := filepath.Join(dir, "regular")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.InspectEndpoint(path); err == nil {
		t.Fatal("accepted regular file")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(socket.Path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.InspectEndpoint(link); err == nil {
		t.Fatal("accepted symlink")
	}
}

// A socket reached through a symlinked directory records the resolved path.
func TestEndpointRecordsTheResolvedPath(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "zalki-endpoint-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", filepath.Join(target, "s.sock"))
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skipf("execution sandbox forbids binding a Unix socket: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	if err := os.Symlink(target, filepath.Join(dir, "via")); err != nil {
		t.Fatal(err)
	}
	endpoint, err := agent.InspectEndpoint(filepath.Join(dir, "via", "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(target, "s.sock"); endpoint.Path != want {
		t.Fatalf("endpoint path = %q, want the resolved path %q", endpoint.Path, want)
	}
}
