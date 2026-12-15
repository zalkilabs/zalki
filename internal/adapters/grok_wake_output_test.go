package adapters_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

type heldWakeOutput struct {
	started chan struct{}
	resume  <-chan struct{}
	fail    bool
}

func (w heldWakeOutput) Write(p []byte) (int, error) {
	close(w.started)
	<-w.resume
	if w.fail {
		return 0, errors.New("fixture output closed")
	}
	return len(p), nil
}

func TestBoundaryDuringWakeOutputNeedsTheCompletedWrite(t *testing.T) {
	t.Run("written", func(t *testing.T) { checkBoundaryDuringWrite(t, false) })
	t.Run("failed", func(t *testing.T) { checkBoundaryDuringWrite(t, true) })
}

func checkBoundaryDuringWrite(t *testing.T, fail bool) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	code := b.code(key)
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	w := heldWakeOutput{make(chan struct{}), hold, fail}
	h := helper{out: &lockedBuffer{}, done: make(chan error, 1)}
	acquire := func(chat, start string) (agent.ListenerHandle, error) {
		return adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", chat, start)
	}
	go func() { h.done <- grok.New().Listen(t.Context(), acquire, grokChat, code, w) }()
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	parent := model.NewUUID()
	sent := make(chan error, 1)
	go func() {
		_, err := b.service.Send(t.Context(), bus.SendRequest{Actor: b.peerID, Capability: b.peerKey, To: b.chat, MessageID: parent, Body: "confirm receipt"})
		sent <- err
	}()
	select {
	case <-w.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not reach its output")
	}
	if _, err := b.service.Ack(b.chat, key, parent); err != nil {
		t.Fatal(err)
	}
	grokEvent(t, b.store, grokChat, "Stop", nil)
	if b.tool(grokChat, "PostToolUse", "read_file") != "" {
		t.Fatal("an unfinished output released a second offer")
	}
	release()
	if err := <-h.done; (err != nil) != fail {
		t.Fatal("unexpected helper result", err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	out := b.tool(grokChat, "PostToolUse", "read_file")
	if fail {
		if out != "" {
			t.Fatal("an unsuccessful write released a second offer")
		}
		return
	}
	requireWakeOffer(t, out, false)
}
