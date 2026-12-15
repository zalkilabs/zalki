package adapters_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestAnInterruptedStartCannotArmAfterTheNextCodeIsIssued(t *testing.T) {
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	old := b.code(key)
	lease, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", grokChat, old)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })
	if listenerHealth(t, b.store, b.chat) != "not_armed" {
		t.Fatal("the lifetime lock alone was reported as a working helper")
	}
	grokEvent(t, b.store, grokChat, "StopCancelled", nil)
	msg := b.send("please deliver on the next tool")
	if msg.Status != model.StatusPendingActivity || strings.Count(b.tool(grokChat, "PostToolUse", "read_file"), "[zalki message "+msg.ID+"]") != 1 {
		t.Fatal("an interrupt lost or woke the queued message")
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	fresh := b.code(key)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	acquire := func(string, string) (agent.ListenerHandle, error) { return lease, nil }
	if err := grok.New().Listen(ctx, acquire, grokChat, old, io.Discard); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatalf("the late helper did not refuse the revoked start: %v", err)
	}
	if listenerHealth(t, b.store, b.chat) != "not_armed" || b.tool(grokChat, "PostToolUse", "read_file") != "" {
		t.Fatal("the late helper advertised idle wake or repeated the queued message")
	}
	h := b.start(fresh)
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	next := b.send("later idle message")
	if next.Status != model.StatusWakeWritten || !strings.Contains(b.end(h, "fresh helper"), "message is waiting") {
		t.Fatal("a subsequent start did not wake the chat")
	}
}

func TestAnInterruptExpiresAnUnredeemedCode(t *testing.T) {
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	old := b.code(key)
	b.tool(grokChat, "PostToolUseFailure", "run_terminal_command")
	grokEvent(t, b.store, grokChat, "StopCancelled", nil)
	m := b.send("waiting after declined setup")
	if out := b.tool(grokChat, "PostToolUse", "read_file"); strings.Count(out, "[zalki message "+m.ID+"]") != 1 || strings.Contains(out, "`listen`") {
		t.Fatal("the declined start hid its queued message or repeated setup")
	}
	if b.tool(grokChat, "PostToolUse", "read_file") != "" {
		t.Fatal("a later interrupt repeated an unstarted command")
	}
	if lease, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", grokChat, old); err == nil {
		lease.Close(nil)
		t.Fatal("an interrupted code was redeemable after another offer")
	}
	if _, err := b.service.IssueListenNonce(b.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("an unstarted command received a second automatic code")
	}
	grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
	if _, fresh := b.keyAndCode(b.connect()); fresh == old {
		t.Fatal("typed repair reused a revoked code")
	}
}

type delayedGrokClose struct {
	*bus.Lease
	started chan struct{}
	proceed <-chan struct{}
}

func (l delayedGrokClose) Close(err error) {
	close(l.started)
	<-l.proceed
	l.Lease.Close(err)
}

func TestAnExactReplyDuringHelperExitRearmsBeforeTurnEnd(t *testing.T) {
	for _, action := range []string{"reply", "ack"} {
		t.Run(action, func(t *testing.T) { checkReplyDuringExit(t, action) })
	}
}

func checkReplyDuringExit(t *testing.T, action string) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	m, code, finish := b.messageWhileHelperCloses(key)
	if action == "reply" {
		reply, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: m.ID, Body: "confirmed"})
		if err != nil || reply.ReplyTo != m.ID {
			t.Fatal("the original message did not get its exact reply", err)
		}
	} else if _, err := b.service.Ack(b.chat, key, m.ID); err != nil {
		t.Fatal(err)
	}
	finish()
	requireExitPhase(t, b, action)
	out := b.tool(grokChat, "PostToolUse", "zalki__"+action+"_message")
	if action == "ack" {
		if out != "" {
			t.Fatal("acknowledgement alone offered re-arm during the turn")
		}
		grokEvent(t, b.store, grokChat, "Stop", nil)
		out = b.tool(grokChat, "PostToolUse", "read_file")
	}
	requireWakeOffer(t, out, false)
	if b.code(key) == code {
		t.Fatal("re-arm reused a spent code")
	}
}

func (b *wakeBed) messageWhileHelperCloses(key string) (model.Message, string, func()) {
	t := b.t
	t.Helper()
	code := b.code(key)
	started, proceed := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(resume)
	acquire := func(id, code string) (agent.ListenerHandle, error) {
		l, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", id, code)
		if err != nil {
			return nil, err
		}
		return delayedGrokClose{l, started, proceed}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	h := helper{&lockedBuffer{}, make(chan error, 1), cancel}
	go func() { h.done <- grok.New().Listen(ctx, acquire, grokChat, code, h.out) }()
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	m := b.send("confirm this message")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper did not reach its exit after waking the chat")
	}
	if m.Status != model.StatusWakeWritten || !strings.Contains(b.tool(grokChat, "PostToolUse", "zalki__list_messages"), m.ID) {
		t.Fatal("the original message did not reach the woken chat")
	}
	return m, code, func() {
		resume()
		b.end(h, "helper that printed the notice")
	}
}

func TestAcknowledgedWakeKeepsItsNextTurnBoundary(t *testing.T) {
	for _, boundary := range []string{"Stop", "UserPromptSubmit"} {
		for _, order := range []string{"before_close", "after_close"} {
			t.Run(boundary+"/"+order, func(t *testing.T) {
				checkAcknowledgedWakeBoundary(t, boundary, order)
			})
		}
	}
}

func checkAcknowledgedWakeBoundary(t *testing.T, boundary, order string) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	m, _, finish := b.messageWhileHelperCloses(key)
	if _, err := b.service.Ack(b.chat, key, m.ID); err != nil {
		t.Fatal(err)
	}
	if order == "after_close" {
		finish()
	}
	if b.tool(grokChat, "PostToolUse", "read_file") != "" {
		t.Fatal("an acknowledgement alone offered re-arm")
	}
	grokEvent(t, b.store, grokChat, boundary, map[string]any{"prompt": "Continue"})
	if order == "before_close" {
		finish()
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	if b.tool(grokChat, "PostToolUse", "read_file") != "" {
		t.Fatal("the next tool repeated the same offer")
	}
}

func requireExitPhase(t *testing.T, b *wakeBed, action string) {
	t.Helper()
	var record struct {
		State struct{ Phase string }
	}
	want := "ready"
	if action == "ack" {
		want = "acknowledged"
	}
	if json.Unmarshal(readHistoryBytes(t, historyFile(t, b)), &record) != nil || record.State.Phase != want {
		t.Fatal("helper exit lost the distinction between a committed reply and an acknowledgement")
	}
}
