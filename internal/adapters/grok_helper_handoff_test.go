package adapters_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// Keep the predecessor's socket open past its printed notice. Its last
// callbacks cannot bind another parent or alter the successor's start code.
func TestAnOpenPredecessorCannotChangeItsSuccessor(t *testing.T) {
	t.Run("delayed_callbacks", func(t *testing.T) { checkOpenPredecessor(t, false) })
	t.Run("interrupt_before_start", func(t *testing.T) { checkOpenPredecessor(t, true) })
}

func checkOpenPredecessor(t *testing.T, interrupt bool) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	old := heldOpenGrokLease(t, b, key)
	grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "Continue."})
	first := b.send("first request")
	if acked, err := old.ValidateDelivery(first.ID); err != nil || acked {
		t.Fatal("the first notice had no pending parent", err)
	}
	old.WakeEmitted(first.ID)
	b.tool(grokChat, "PostToolUse", "zalki__list_messages")
	respondToFirstWake(t, b, key, first.ID, "reply")
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	next := b.code(key)
	if interrupt {
		grokEvent(t, b.store, grokChat, "StopCancelled", nil)
		old.Close(nil)
		if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
			t.Fatal("a previous lease gave an interrupted, unused code another offer")
		}
		if l, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", grokChat, next); l != nil || err == nil {
			t.Fatal("an interrupted successor could start")
		}
		return
	}
	path := historyFile(t, b)
	before := readHistoryBytes(t, path)
	other := b.send("second request while the chat is busy")
	if _, err := old.ValidateDelivery(other.ID); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("the old helper accepted a new parent after handing off its cycle", err)
	}
	old.WakeEmitted(first.ID)
	old.Close(nil)
	if !bytes.Equal(before, readHistoryBytes(t, path)) {
		t.Fatal("the old helper changed history after a new code was issued")
	}
	if out := b.tool(grokChat, "PostToolUse", "read_file"); strings.Count(out, "[zalki message "+other.ID+"]") != 1 {
		t.Fatal("the queued message did not reach the chat")
	}
	h := b.start(next)
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	if b.send("last idle request").Status != model.StatusWakeWritten || !strings.Contains(b.end(h, "successor"), "message is waiting") {
		t.Fatal("the successor did not wake for its own message")
	}
}

func heldOpenGrokLease(t *testing.T, b *wakeBed, key string) *bus.Lease {
	t.Helper()
	old, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", grokChat, b.code(key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { old.Close(nil) })
	socket, clean, err := wakelisten.Open("zalki-grok-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(clean)
	t.Cleanup(func() { _ = socket.Close() })
	// The test drives the lease callbacks itself while the endpoint is visible.
	go func() {
		for {
			conn, err := socket.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	endpoint, err := agent.InspectEndpoint(socket.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Arm(endpoint); err != nil {
		t.Fatal(err)
	}
	return old
}

// A close can fall on either side of each step from an answer to a new
// helper. Pause the first helper while it still holds the lifetime lock.
func TestOneNewHelperAcrossEveryCloseBoundary(t *testing.T) {
	for _, response := range []string{"reply", "ack_stop", "ack_prompt"} {
		for _, order := range []string{"before_response", "before_offer", "after_offer", "after_code", "during_start"} {
			t.Run(response+"/"+order, func(t *testing.T) {
				checkHelperHandoff(t, response, order)
			})
		}
	}
}

func checkHelperHandoff(t *testing.T, response, order string) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	first, oldCode, finish := b.messageWhileHelperCloses(key)
	path := historyFile(t, b)
	priorCycle := readCycleID(t, path)
	if order == "before_response" {
		finish()
	}
	respondToFirstWake(t, b, key, first.ID, response)
	if order == "before_offer" {
		finish()
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	nextCycle := readCycleID(t, path)
	if priorCycle == nextCycle {
		t.Fatal("the new offer reused the first helper's cycle")
	}
	if order == "after_offer" {
		requireUnchangedByClose(t, path, finish)
	}
	code := b.code(key)
	if code == oldCode || readCycleID(t, path) != nextCycle {
		t.Fatal("the fresh code did not belong to its own offer")
	}
	if order == "after_code" {
		requireUnchangedByClose(t, path, finish)
	}
	if text := b.tool(grokChat, "PostToolUse", "read_file"); text != "" {
		t.Fatal("the old wake produced a second setup offer")
	}
	h := b.start(code)
	if order == "during_start" {
		select {
		case <-h.done:
			t.Fatal("the next helper exited while its predecessor held the lock")
		case <-time.After(150 * time.Millisecond):
			finish()
		}
	}
	b.waitRunning(h)
	if readCycleID(t, path) != nextCycle {
		t.Fatal("the winning lease was bound to a different offer")
	}
	verifySuccessorWake(t, b, h, first.ID, key, response)
}

func verifySuccessorWake(t *testing.T, b *wakeBed, h helper, parent, key, response string) {
	t.Helper()
	grokEvent(t, b.store, grokChat, "Stop", nil)
	second := b.send("a distinct second request")
	if second.ID == parent || second.Status != model.StatusWakeWritten || !strings.Contains(b.end(h, "next helper"), "message is waiting") {
		t.Fatal("the successor failed to wake for a distinct second message")
	}
	out := b.tool(grokChat, "PostToolUse", "zalki__list_messages")
	if strings.Count(out, "[zalki message "+second.ID+"]") != 1 || strings.Contains(out, parent) || strings.Contains(out, "`listen`") {
		t.Fatal("the second message did not arrive alone, exactly once")
	}
	reply, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: second.ID, Body: "Second answer."})
	if err != nil || reply.ReplyTo != second.ID {
		t.Fatal("the second answer did not reach its own parent", err)
	}
	messages, err := (&bus.Service{Store: b.store}).ReadMessages(bus.MessageQuery{Actor: b.chat, Capability: key, Sent: true, To: b.peerID})
	want := 1
	if response == "reply" {
		want = 2
	}
	if err != nil || len(messages.Messages) != want {
		t.Fatal("handoff duplicated or lost an answer", err)
	}
}

func readCycleID(t *testing.T, path string) string {
	t.Helper()
	var record struct {
		ID string `json:"cycle_id"`
	}
	if json.Unmarshal(readHistoryBytes(t, path), &record) != nil || !model.IsCanonicalUUID(record.ID) {
		t.Fatal("the offer had no cycle identity")
	}
	return record.ID
}

func requireUnchangedByClose(t *testing.T, path string, finish func()) {
	t.Helper()
	before := readHistoryBytes(t, path)
	finish()
	if !bytes.Equal(before, readHistoryBytes(t, path)) {
		t.Fatal("the old close changed the successor's reservation")
	}
}

func respondToFirstWake(t *testing.T, b *wakeBed, key, parent, response string) {
	t.Helper()
	if response == "reply" {
		r, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: parent, Body: "First answer."})
		if err != nil || r.ReplyTo != parent {
			t.Fatal("the original message did not get its exact reply", err)
		}
		return
	}
	if _, err := b.service.Ack(b.chat, key, parent); err != nil {
		t.Fatal(err)
	}
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("an acknowledgement alone earned a successor")
	}
	if response == "ack_stop" {
		grokEvent(t, b.store, grokChat, "Stop", nil)
	} else {
		grokEvent(t, b.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "Continue."})
	}
}
