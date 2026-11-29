package wakelisten

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

type fakeLease struct {
	generation string
	pending    map[string]bool // message ID -> acknowledged
	validated  []string
	emitted    []string
}

func (f *fakeLease) Generation() string { return f.generation }
func (f *fakeLease) ValidateDelivery(id string) (bool, error) {
	f.validated = append(f.validated, id)
	acknowledged, ok := f.pending[id]
	if !ok {
		return false, errors.New("not a pending message")
	}
	return acknowledged, nil
}
func (f *fakeLease) WakeEmitted(id string) { f.emitted = append(f.emitted, id) }

// consumeOne gives Consume one hint over a pipe and returns the echo and the error.
func consumeOne(t *testing.T, lease *fakeLease, hint Hint, wake func(string) error) ([]byte, error) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() { defer server.Close(); done <- Consume(server, lease, "Test", wake) }()
	if err := json.NewEncoder(client).Encode(hint); err != nil {
		t.Fatal(err)
	}
	echo, _ := io.ReadAll(client)
	return echo, <-done
}

func TestConsumeRejectsMisboundHintsWithoutWakeOrEcho(t *testing.T) {
	pending := model.NewUUID()
	for name, hint := range map[string]Hint{
		"stale generation": {MessageID: pending, Generation: "old"},
		"unknown message":  {MessageID: model.NewUUID(), Generation: "current"},
	} {
		t.Run(name, func(t *testing.T) {
			lease := &fakeLease{generation: "current", pending: map[string]bool{pending: false}}
			woken := 0
			echo, err := consumeOne(t, lease, hint, func(string) error { woken++; return nil })
			if err == nil || woken != 0 || len(echo) != 0 || len(lease.emitted) != 0 {
				t.Fatalf("misbound hint: err=%v woken=%d echo=%q emitted=%v", err, woken, echo, lease.emitted)
			}
			if name == "stale generation" && (len(lease.validated) != 0 || err.Error() != "stale Test wake generation") {
				t.Fatalf("a stale generation reached validation or lost its label: %v %v", lease.validated, err)
			}
		})
	}
}

func TestConsumeWakesOnlyUnreadMessagesAndEchoesTheHint(t *testing.T) {
	fresh, read := model.NewUUID(), model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{fresh: false, read: true}}
	var woken []string
	wake := func(id string) error { woken = append(woken, id); return nil }
	echo, err := consumeOne(t, lease, Hint{MessageID: fresh, Generation: "current"}, wake)
	var back Hint
	if err != nil || len(woken) != 1 || woken[0] != fresh || len(lease.emitted) != 1 || json.Unmarshal(echo, &back) != nil || back != (Hint{MessageID: fresh, Generation: "current"}) {
		t.Fatalf("fresh hint: err=%v woken=%v emitted=%v echo=%q", err, woken, lease.emitted, echo)
	}
	echo, err = consumeOne(t, lease, Hint{MessageID: read, Generation: "current"}, wake)
	if err != nil || len(woken) != 1 || len(lease.emitted) != 1 || len(echo) == 0 {
		t.Fatalf("a message that is already read woke again or lost its echo: err=%v woken=%v echo=%q", err, woken, echo)
	}
}

func TestConsumeKeepsTheCauseOfAFailedWakeAndSendsNoEcho(t *testing.T) {
	id := model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{id: false}}
	cause := errors.New("wake failed")
	echo, err := consumeOne(t, lease, Hint{MessageID: id, Generation: "current"}, func(string) error { return cause })
	if !errors.Is(err, cause) || len(echo) != 0 || len(lease.emitted) != 0 {
		t.Fatalf("failed wake: err=%v echo=%q emitted=%v", err, echo, lease.emitted)
	}
}

// Signal and Serve work together over a real private socket: the sender gets
// wake_written when the listener echoes, and a wrong generation is rejected, not fatal.
func TestSignalAndServeOverAPrivateSocket(t *testing.T) {
	listener, cleanup, err := Open("zalki-wake-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	defer listener.Close()
	id := model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{id: false}}
	ctx, cancel := context.WithCancel(t.Context())
	var rejected []error
	woken := make(chan string, 4)
	served := make(chan error, 1)
	go func() {
		served <- Serve(ctx, listener, lease, "Test", func(m string) error { woken <- m; return nil }, func(error) bool { return false }, func(e error) { rejected = append(rejected, e) })
	}()
	endpoint, err := agent.InspectEndpoint(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	target := model.Session{Generation: "current", Listener: &model.ListenerLease{ID: model.NewUUID(), Generation: "current", Endpoint: *endpoint}}
	receipt := Signal(ctx, Hint{MessageID: id, Generation: "current"}, target, "Test listener")
	if receipt.Status != model.StatusWakeWritten || receipt.Error != "" {
		t.Fatalf("receipt = %+v", receipt)
	}
	select {
	case got := <-woken:
		if got != id {
			t.Fatalf("woken %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the listener did not wake")
	}
	wrong := Signal(ctx, Hint{MessageID: id, Generation: "other"}, target, "Test listener")
	if wrong.Status != model.StatusWakeUncertain || wrong.Error == "" {
		t.Fatalf("a wrong generation gave %+v", wrong)
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("serve after cancel: %v", err)
	}
	if len(rejected) != 1 {
		t.Fatalf("rejected %v, want the one stale hint", rejected)
	}
}

func TestSignalWithoutAListenerKeepsThePendingStatus(t *testing.T) {
	receipt := Signal(t.Context(), Hint{MessageID: model.NewUUID(), Generation: "g"}, model.Session{Generation: "g", Listener: &model.ListenerLease{}}, "Test listener")
	if receipt.Status != model.StatusPendingActivity || !strings.HasPrefix(receipt.Error, "Test listener unavailable: ") {
		t.Fatalf("receipt = %+v", receipt)
	}
}

func TestConsumeRefusesAHintLargerThanTheLimit(t *testing.T) {
	id := model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{id: false}}
	big, _ := json.Marshal(map[string]string{"message_id": id, "generation": "current", "padding": strings.Repeat("x", maxHintBytes)})
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		done <- Consume(server, lease, "Test", func(string) error { return nil })
	}()
	go func() { _, _ = client.Write(append(big, '\n')) }()
	if err := <-done; err == nil || len(lease.emitted) != 0 {
		t.Fatalf("a hint larger than %d bytes was accepted: %v", maxHintBytes, err)
	}
}

func TestOpenMakesASocketOnlyTheUserCanUse(t *testing.T) {
	listener, cleanup, err := Open("zalki-wake-mode-")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	defer listener.Close()
	info, err := os.Stat(listener.Addr().String())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v, error %v", info.Mode().Perm(), err)
	}
	dir := filepath.Dir(listener.Addr().String())
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("cleanup left %s (%v)", dir, err)
	}
}

// A fatal error ends Serve and is returned; an ordinary one is only rejected.
func TestServeEndsOnAFatalError(t *testing.T) {
	listener, cleanup, err := Open("zalki-wake-fatal-")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	defer listener.Close()
	id := model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{id: false}}
	cause := errors.New("output closed")
	served := make(chan error, 1)
	go func() {
		served <- Serve(t.Context(), listener, lease, "Test", func(string) error { return cause }, func(err error) bool { return errors.Is(err, cause) }, func(error) {})
	}()
	endpoint, err := agent.InspectEndpoint(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	target := model.Session{Generation: "current", Listener: &model.ListenerLease{ID: model.NewUUID(), Generation: "current", Endpoint: *endpoint}}
	_ = Signal(t.Context(), Hint{MessageID: id, Generation: "current"}, target, "Test listener")
	select {
	case err := <-served:
		if !errors.Is(err, cause) {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serve did not end on a fatal error")
	}
}
