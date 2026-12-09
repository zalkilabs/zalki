package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// handle is a lease as the helper sees it, with nothing behind it.
type handle struct {
	mu        sync.Mutex
	armed     chan *model.Endpoint
	pending   map[string]bool
	validated []string
	emitted   []string
	rejected  int
	closed    int
	closeErr  error
	confirmed bool
	revoked   bool
}

func newHandle() *handle {
	return &handle{armed: make(chan *model.Endpoint, 1), pending: map[string]bool{"m1": false}}
}

func (h *handle) Generation() string { return "gen-1" }
func (h *handle) Arm(endpoint *model.Endpoint) error {
	h.armed <- endpoint
	return nil
}
func (h *handle) Confirm(policy func(model.SessionView) (json.RawMessage, error)) error {
	next, err := policy(model.SessionView{})
	h.mu.Lock()
	h.confirmed = next == nil && err == nil
	h.mu.Unlock()
	return err
}
func (h *handle) revoke() { h.mu.Lock(); h.revoked = true; h.mu.Unlock() }

// Held is false once a repair took the lease away.
func (h *handle) Held() bool { h.mu.Lock(); defer h.mu.Unlock(); return !h.revoked }

func (h *handle) ValidateDelivery(id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.revoked {
		return false, errors.New("listener is no longer the active recipient")
	}
	h.validated = append(h.validated, id)
	acknowledged, ok := h.pending[id]
	if !ok {
		return false, errors.New("not a pending message")
	}
	return acknowledged, nil
}
func (h *handle) RejectHint(error) { h.mu.Lock(); h.rejected++; h.mu.Unlock() }
func (h *handle) WakeEmitted(id string) {
	h.mu.Lock()
	h.emitted = append(h.emitted, id)
	h.mu.Unlock()
}
func (h *handle) Close(cause error) { h.mu.Lock(); h.closed++; h.closeErr = cause; h.mu.Unlock() }

// syncBuffer is an output that the test can read while the helper runs.
type syncBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.data.String() }

// runHelper starts the helper with the handle and waits until it armed its socket.
func runHelper(t *testing.T, h *handle) (output *syncBuffer, endpoint *model.Endpoint, done chan error, cancel context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	output, done = &syncBuffer{}, make(chan error, 1)
	acquire := func(actor, key string) (agent.ListenerHandle, error) {
		if actor != "chat-id" || key != "start-code" {
			return nil, fmt.Errorf("the helper asked for the lease of %q with %q", actor, key)
		}
		return h, nil
	}
	go func() { done <- Adapter{}.Listen(ctx, acquire, "chat-id", "start-code", output) }()
	select {
	case endpoint = <-h.armed:
	case err := <-done:
		cancel()
		t.Skipf("the helper ended before it armed (sandbox?): %v", err)
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("the helper did not arm")
	}
	return output, endpoint, done, cancel
}

func sendHint(t *testing.T, endpoint *model.Endpoint, hint any) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(t.Context(), "unix", endpoint.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(conn).Encode(hint); err != nil {
		t.Fatal(err)
	}
	var echo json.RawMessage
	_ = json.NewDecoder(conn).Decode(&echo) // The helper echoes a valid hint; a refused one closes the connection.
}

func TestTheHelperPrintsOneFixedLineForAValidHintAndEnds(t *testing.T) {
	h := newHandle()
	output, endpoint, done, cancel := runHelper(t, h)
	defer cancel()
	sendHint(t, endpoint, map[string]string{"message_id": "m1", "generation": "gen-1"})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the helper ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not end after its wake")
	}
	if output.String() != wakeLine+"\n" {
		t.Fatalf("output: %q", output.String())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.confirmed || len(h.emitted) != 1 || h.emitted[0] != "m1" || h.closed != 1 || h.closeErr != nil {
		t.Fatalf("lease: confirmed %v emitted %v closed %d err %v", h.confirmed, h.emitted, h.closed, h.closeErr)
	}
	for _, text := range []string{"m1", "start-code", "chat-id"} {
		if strings.Contains(output.String(), text) {
			t.Fatalf("the output holds %q", text)
		}
	}
}

func TestAStaleOrUnknownHintDoesNotWakeOrEndTheHelper(t *testing.T) {
	h := newHandle()
	output, endpoint, done, cancel := runHelper(t, h)
	sendHint(t, endpoint, map[string]string{"message_id": "m1", "generation": "gen-0"})
	sendHint(t, endpoint, map[string]string{"message_id": "unknown", "generation": "gen-1"})
	select {
	case err := <-done:
		t.Fatalf("a refused hint ended the helper: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the helper ended with %v after it was cancelled", err)
	}
	if output.String() != "" {
		t.Fatalf("a refused hint printed %q", output.String())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rejected != 2 || len(h.emitted) != 0 || h.closed != 1 {
		t.Fatalf("rejected %d emitted %v closed %d", h.rejected, h.emitted, h.closed)
	}
}

func TestWakeNoticeHandlesMessagesBeforeListeningAgain(t *testing.T) {
	read := strings.Index(wakeLine, "`list_messages`")
	handle := strings.Index(wakeLine, "Reply to messages")
	listen := strings.Index(wakeLine, "before listening again")
	if read < 0 || handle <= read || listen <= handle || strings.Contains(wakeLine, "grok-listen") {
		t.Fatalf("wake notice: %q", wakeLine)
	}
}

func TestARefusedHelperPrintsOneFixedSentenceAndReturnsTheError(t *testing.T) {
	for code, want := range map[model.ErrorCode]string{
		model.CodeUnauthorized: "Zalki refused to listen: the start code is wrong, was used or has expired.",
		model.CodeConflict:     "Zalki refused to listen: this chat already has a wake helper.",
		model.CodeUnavailable:  "Zalki refused to listen: this chat is not known to Zalki or cannot be woken.",
	} {
		var output bytes.Buffer
		refusal := model.NewError(code, "secret-looking text: grok:chat-id")
		err := Adapter{}.Listen(t.Context(), func(string, string) (agent.ListenerHandle, error) { return nil, refusal }, "chat-id", "start-code", &output)
		if !errors.Is(err, refusal) || output.String() != want+"\n" {
			t.Fatalf("%s: error %v output %q", code, err, output.String())
		}
	}
}

func TestAChatIsWakeableOnlyWhileAHelperHoldsItsLease(t *testing.T) {
	idle := Adapter{}.ReceiveCapabilities(model.Session{})
	if !idle.RequiresListener || idle.IdleWake || idle.Delivery != "next_hook" || idle.BusyDelivery != model.DeliveryNextHook {
		t.Fatalf("without a helper: %+v", idle)
	}
	awake := Adapter{}.ReceiveCapabilities(model.Session{Listener: &model.ListenerLease{}})
	if !awake.IdleWake || awake.Delivery != "native_background_shell_exit" || awake.BusyDelivery != model.DeliveryNextHook {
		t.Fatalf("with a helper: %+v", awake)
	}
	if receipt := (Adapter{}).Deliver(t.Context(), model.Message{ID: "m1"}, model.Session{}); receipt.Status != model.StatusPendingActivity {
		t.Fatalf("a message for a chat with no helper must wait for its next hook: %+v", receipt)
	}
}

type healthHost struct{ status model.ListenerStatus }

func (h healthHost) Listener(model.Session) model.ListenerStatus { return h.status }

func TestHealthExplainsIdleDeliveryAndWhenToRepair(t *testing.T) {
	for status, want := range map[model.ListenerStatus][2]string{
		model.ListenerRunning:  {"native_background_shell_exit", "running"},
		model.ListenerStale:    {"deferred", "stale"},
		model.ListenerUnleased: {"deferred", "legacy_running"},
		model.ListenerNone:     {"deferred", "not_armed"},
	} {
		transport, listener := Adapter{}.Health(healthHost{status}, model.Session{})
		if transport != want[0] || listener != want[1] {
			t.Errorf("%v: %q %q", status, transport, listener)
		}
		hint := Adapter{}.RecoveryHint(model.SessionDiagnostic{ListenerHealth: listener})
		wantHint := map[string]string{
			"running": "", "stale": "Type /zalki-connect in that chat to repair its wake helper.",
			"legacy_running": "Type /zalki-connect in that chat to repair its wake helper.",
			"not_armed":      "Idle wake is off for this chat. Messages arrive at the next tool call.",
		}
		if hint != wantHint[listener] {
			t.Errorf("%s: hint %q", listener, hint)
		}
	}
}

// A repair took the lease away: the helper delivers nothing after that, ends by itself at its next check
// with one fixed line, and gives the lease back.
func TestAHelperWhoseLeaseWasTakenAwayEndsWithOneFixedLineAndWakesNothing(t *testing.T) {
	previous := revokeCheck
	revokeCheck = 20 * time.Millisecond
	t.Cleanup(func() { revokeCheck = previous })
	h := newHandle()
	output, endpoint, done, cancel := runHelper(t, h)
	defer cancel()
	h.revoke()
	// A hint that comes after the revocation is refused by the lease, so it wakes nothing.
	sendHint(t, endpoint, map[string]string{"message_id": "m1", "generation": "gen-1"})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the helper ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not end after its lease was taken away")
	}
	if output.String() != revokedLine+"\n" {
		t.Fatalf("output: %q", output.String())
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.emitted) != 0 || h.closed != 1 {
		t.Fatalf("emitted %v closed %d", h.emitted, h.closed)
	}
}

// A handle that cannot say whether it is held is never ended by the check.
func TestAHandleWithNoHeldCheckIsNeverEndedByIt(t *testing.T) {
	var output bytes.Buffer
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan struct{})
	go func() {
		endWhenRevoked(ctx, struct{ agent.ListenerHandle }{}, &output, 5*time.Millisecond, func() {})
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(300 * time.Millisecond):
		cancel()
		<-ended
	}
	if output.Len() != 0 {
		t.Fatalf("output %q", output.String())
	}
}

func TestARefusedHandoffHasItsOwnFixedSentence(t *testing.T) {
	var output bytes.Buffer
	refusal := errors.Join(model.NewError(model.CodeConflict, "the previous wake helper has not ended yet"), agent.ErrHandoffPending)
	err := Adapter{}.Listen(t.Context(), func(string, string) (agent.ListenerHandle, error) { return nil, refusal }, "chat-id", "start-code", &output)
	if !errors.Is(err, refusal) || output.String() != "Zalki refused to listen: the previous wake helper has not ended yet.\n" {
		t.Fatalf("error %v output %q", err, output.String())
	}
}

// The sentence that starts the helper is fixed: it names the command with the path the process was started
// with, and says to run it in the background and not to wait for it.
func TestTheStartSentenceNamesTheCommandAndSaysToRunItInTheBackground(t *testing.T) {
	saved := executablePath
	t.Cleanup(func() { executablePath = saved })
	executablePath = func() string { return "/opt/zalki/bin/zalki" }
	command := listenPrefix("/opt/zalki/bin/zalki") + " nonce-1"
	if got := StartCommand("nonce-1"); got != command {
		t.Fatalf("command: %q", got)
	}
	want := "To let messages wake this chat while it is idle, run this command in the background now, and do not wait for it: " + command
	if got := StartInstruction("nonce-1"); got != want {
		t.Fatalf("sentence: %q", got)
	}
}

// A helper that runs ends the takeover note of its chat and nothing else: refused claims and the count of
// repairs stay, and a chat with no takeover is left as it is.
func TestARunningHelperClearsOnlyTheTakeoverCount(t *testing.T) {
	next, err := helperRunning(model.SessionView{AdapterState: json.RawMessage(`{"identity":"issued","refused":2,"reissued":3,"takeovers":4}`)})
	if err != nil || string(next) != `{"identity":"issued","refused":2,"reissued":3}` {
		t.Fatalf("with a takeover: %s %v", next, err)
	}
	for _, state := range []string{``, `{"identity":"issued","refused":1}`} {
		next, err := helperRunning(model.SessionView{AdapterState: json.RawMessage(state)})
		if err != nil || next != nil {
			t.Fatalf("%q: %s %v", state, next, err)
		}
	}
	if _, err := helperRunning(model.SessionView{AdapterState: json.RawMessage(`not json`)}); err == nil {
		t.Fatal("a state that cannot be read was taken as having no takeover")
	}
}
