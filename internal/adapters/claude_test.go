package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/claude"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func listenClaudeSocket(t *testing.T) (*net.UnixListener, *model.Endpoint) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "zalki-socket-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "receiver.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(err, syscall.EPERM) {
		t.Skip("execution sandbox blocks Unix socket bind")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	endpoint, err := agent.InspectEndpoint(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return listener, endpoint
}

func requireIdentityMissing(t *testing.T, err error) {
	t.Helper()
	if !strings.Contains(err.Error(), "identity missing") {
		t.Fatal("a socket without a session id variable was refused for another reason", err)
	}
}

func TestClaudeRegistrationIdentityAndHealth(t *testing.T) {
	listener, endpoint := listenClaudeSocket(t)
	adapter := claude.New()
	id := model.NewUUID()
	t.Setenv("CLAUDE_CODE_SESSION_ID", strings.ToUpper(id))
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
	registration, err := adapter.RegisterHook(agent.HookInput{SessionID: id})
	if err != nil || registration.Endpoint == nil || *registration.Endpoint != *endpoint || registration.PreserveGeneration {
		t.Fatal("matching native identity did not bind the exact endpoint", err)
	}
	if transport, _ := adapter.Health(nil, model.Session{Endpoint: endpoint}); transport != "bound_socket_present" {
		t.Fatal("registered endpoint is unavailable", transport)
	}
	// Verify actual startup composition binds this endpoint, rather than only
	// checking RegisterHook in isolation from Service and the Builtin registry.
	store := adapterTestStore(t)
	service := bus.Service{Store: store}
	input, err := json.Marshal(agent.HookInput{SessionID: id, CWD: "/workspace", Event: "SessionStart"})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := service.Hook(t.Context(), "claude", hookReader("claude", input), &output); err != nil {
		t.Fatal(err)
	}
	current := adapterTestSession(t, store, "claude:"+id)
	if current.Endpoint == nil || *current.Endpoint != *endpoint || !bytes.Contains(output.Bytes(), []byte(current.ID)) {
		t.Fatal("startup did not bind and announce the native Claude session")
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", model.NewUUID())
	if err := service.Hook(t.Context(), "claude", hookReader("claude", input), &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a hook for another native session")
	}
	if after := adapterTestSession(t, store, current.ID); after.Generation != current.Generation {
		t.Fatal("rejected startup replaced the receiving registration")
	}
	// A call that carries the messaging socket must also carry the session id variable: without it
	// another process could register as this client with a socket it inherited. (Until this rule an
	// absent variable was accepted.)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if _, err := adapter.RegisterHook(agent.HookInput{SessionID: id}); err == nil {
		t.Fatal("a socket without a session id variable was accepted")
	} else {
		requireIdentityMissing(t, err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: endpoint.Path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	transport, _ := adapter.Health(nil, model.Session{Endpoint: endpoint})
	if transport != "socket_unavailable" {
		t.Fatal("health accepted a replaced endpoint", transport)
	}
	if hint := adapter.RecoveryHint(model.SessionDiagnostic{TransportHealth: transport}); !strings.Contains(hint, "default integration") || strings.Contains(hint, "enabled") {
		t.Fatalf("socket recovery still suggests an opt-in integration: %q", hint)
	}
	receipt := adapter.Deliver(context.Background(), model.Message{ID: model.NewUUID(), Body: "stale binding"}, model.Session{Endpoint: endpoint})
	if receipt.Status != model.StatusNotSent || receipt.Error == "" || receipt.At == "" {
		t.Fatalf("delivery accepted a replaced endpoint: %+v", receipt)
	}
}

func TestClaudeServiceWritesOnceAndPreservesSenderLabel(t *testing.T) {
	listener, endpoint := listenClaudeSocket(t)
	store := adapterTestStore(t)
	from, key := registerAdapterSession(t, store, "codex")
	to, _, err := store.Register("claude", model.NewUUID(), "/workspace", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	service := bus.Service{Store: store}
	request := bus.SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: model.NewUUID(), Body: "write once"}
	for range 2 {
		msg, err := service.Send(context.Background(), request)
		if err != nil || msg.Status != model.StatusTransportWritten || msg.FromLabel != "Codex" {
			t.Fatal("native delivery or idempotent retry failed", msg.Status, err)
		}
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var frame struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(conn).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(frame.Message.Content, "From: Codex") || strings.Contains(frame.Message.Content, key) {
		t.Fatal("sender label or capability privacy changed")
	}
	if err := listener.SetDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if conn, err := listener.Accept(); err == nil {
		conn.Close()
		t.Fatal("idempotent retry dialed Claude a second time")
	} else {
		var timeout net.Error
		if !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Fatal("failed to observe the socket", err)
		}
	}
}

// Only a compaction keeps the registration of a Claude chat.
func TestClaudeKeepsTheRegistrationByTheSourceOfTheStart(t *testing.T) {
	_, endpoint := listenClaudeSocket(t)
	adapter := claude.New()
	id := model.NewUUID()
	t.Setenv("CLAUDE_CODE_SESSION_ID", id)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
	for source, want := range map[string][2]bool{
		"compact": {true, false}, "startup": {false, true}, "resume": {false, true}, "": {false, true}, "clear": {false, false}, "Compact": {false, false},
	} {
		registration, err := adapter.RegisterHook(agent.HookInput{SessionID: id, Source: source})
		if err != nil || registration.PreserveGeneration != want[0] || registration.PreserveUnlessLive != want[1] || registration.Endpoint == nil {
			t.Errorf("source %q: preserve %v, unless live %v (want %v), endpoint %v, error %v", source, registration.PreserveGeneration, registration.PreserveUnlessLive, want, registration.Endpoint, err)
		}
	}
}
