package cursor

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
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
	rejected   int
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

type failingOutput struct{}

func (failingOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// sendHint delivers one hint to consumeHint and returns whatever was echoed to
// the sender, and consumeHint's error.
func sendHint(t *testing.T, lease *fakeLease, hint wakeHint, output io.Writer) ([]byte, error) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		defer server.Close()
		done <- consumeHint(server, lease, output)
	}()
	if err := json.NewEncoder(client).Encode(hint); err != nil {
		t.Fatal(err)
	}
	echo, _ := io.ReadAll(client)
	return echo, <-done
}

func TestCursorHintRejectsMisboundHintsWithoutOutput(t *testing.T) {
	pending := model.NewUUID()
	for name, hint := range map[string]wakeHint{
		"stale generation":  {MessageID: pending, Generation: "old-generation"},
		"unknown message":   {MessageID: model.NewUUID(), Generation: "current"},
		"injected identity": {MessageID: "\nZALKI_WAKE injected", Generation: "current"},
	} {
		t.Run(name, func(t *testing.T) {
			lease := &fakeLease{generation: "current", pending: map[string]bool{pending: false}}
			var out bytes.Buffer
			echo, err := sendHint(t, lease, hint, &out)
			if err == nil || out.Len() != 0 || len(echo) != 0 || len(lease.emitted) != 0 {
				t.Fatalf("misbound hint produced output or echo: out=%q echo=%q err=%v", out.String(), echo, err)
			}
			if name == "stale generation" && len(lease.validated) != 0 {
				t.Fatal("a stale generation reached journal validation")
			}
		})
	}
}

func TestCursorHintEmitsOnlyUnacknowledgedMessages(t *testing.T) {
	fresh, acked := model.NewUUID(), model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{fresh: false, acked: true}}
	var out bytes.Buffer
	echo, err := sendHint(t, lease, wakeHint{MessageID: fresh, Generation: "current"}, &out)
	if err != nil || out.String() != "ZALKI_WAKE "+fresh+"\n" || len(lease.emitted) != 1 {
		t.Fatalf("valid hint did not wake the model once: %q %v", out.String(), err)
	}
	var response wakeHint
	if json.Unmarshal(echo, &response) != nil || response != (wakeHint{MessageID: fresh, Generation: "current"}) {
		t.Fatalf("valid hint was not echoed exactly: %q", echo)
	}
	out.Reset()
	echo, err = sendHint(t, lease, wakeHint{MessageID: acked, Generation: "current"}, &out)
	if err != nil || out.Len() != 0 || len(echo) == 0 || len(lease.emitted) != 1 {
		t.Fatalf("acknowledged message woke the model again or lost its echo: %q %q %v", out.String(), echo, err)
	}
}

func TestCursorWakeOutputFailurePreservesCause(t *testing.T) {
	id := model.NewUUID()
	lease := &fakeLease{generation: "current", pending: map[string]bool{id: false}}
	echo, err := sendHint(t, lease, wakeHint{MessageID: id, Generation: "current"}, failingOutput{})
	if !errors.Is(err, errListenerOutput) || !errors.Is(err, io.ErrClosedPipe) || len(echo) != 0 {
		t.Fatalf("wake output failure lost its classification or underlying cause: %v", err)
	}
}

// handle is a core lease that accepts everything and remembers the armed endpoint.
type handle struct {
	fakeLease
	armed chan model.Endpoint
}

func (h *handle) Arm(e *model.Endpoint) error                                    { h.armed <- *e; return nil }
func (h *handle) Confirm(func(model.SessionView) (json.RawMessage, error)) error { return nil }
func (h *handle) RejectHint(error)                                               { h.rejected++ }
func (h *handle) Close(error)                                                    {}

// afterReady lets the first line through (the READY line) and then fails.
type afterReady struct{ lines int }

func (w *afterReady) Write(p []byte) (int, error) {
	w.lines++
	if w.lines > 1 {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

// A listener whose output cannot be written has not been set up: it ends, so
// that core's recovery guard stays, and does not keep running for ever.
func TestListenEndsWhenItsOutputFails(t *testing.T) {
	id := model.NewUUID()
	lease := &handle{fakeLease: fakeLease{generation: "current", pending: map[string]bool{id: false}}, armed: make(chan model.Endpoint, 1)}
	done := make(chan error, 1)
	go func() {
		done <- Listen(t.Context(), func(string, string) (agent.ListenerHandle, error) { return lease, nil }, agent.InspectEndpoint, "actor", "key", &afterReady{})
	}()
	var endpoint model.Endpoint
	select {
	case endpoint = <-lease.armed:
	case <-time.After(5 * time.Second):
		t.Fatal("the listener was not armed")
	}
	target := model.Session{Kind: "cursor", Generation: "current", Listener: &model.ListenerLease{ID: model.NewUUID(), Generation: "current", Endpoint: endpoint}}
	_ = signalCursor(t.Context(), model.Message{ID: id}, target)
	select {
	case err := <-done:
		if !errors.Is(err, errListenerOutput) || !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("listener ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the listener kept running after its output failed")
	}
}
