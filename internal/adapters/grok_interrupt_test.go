package adapters_test

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestAnInterruptLeavesTheOriginalMessageForTheNextTool(t *testing.T) {
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", nil)
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), true)
	key := bed.firstKey()
	old := bed.start(bed.code(key))
	bed.waitRunning(old)
	grokEvent(t, bed.store, grokChat, "StopCancelled", nil)
	if health := listenerHealth(t, bed.store, bed.chat); health != "not_armed" {
		t.Fatal("doctor reported an active or broken helper after an interrupt")
	}
	pending := bed.send("queued after interrupt")
	if pending.Status != model.StatusPendingActivity || adapterTestSession(t, bed.store, bed.chat).Listener != nil {
		t.Fatal("the interrupted helper could still wake the chat")
	}
	if out := bed.end(old, "interrupted helper"); strings.Contains(out, "message is waiting") {
		t.Fatal("the interrupted helper printed a message notice")
	}
	if _, err := bed.service.IssueListenNonce(bed.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("an interrupted cycle could start before the next eligible hook")
	}
	out := bed.tool(grokChat, "PostToolUse", "read_file")
	if strings.Count(out, "[zalki message "+pending.ID+"]") != 1 || strings.Contains(out, "`listen`") {
		t.Fatal("the next normal tool did not deliver the original ID once")
	}
	offer := bed.tool(grokChat, "PostToolUse", "read_file")
	requireWakeOffer(t, offer, false)
	h := bed.start(bed.code(key))
	bed.waitRunning(h)
	grokEvent(t, bed.store, grokChat, "Stop", nil)
	next := bed.send("idle after interrupt")
	if next.Status != model.StatusWakeWritten || !strings.Contains(bed.end(h, "next helper"), "message is waiting") {
		t.Fatal("a later idle request could not wake the chat")
	}
	out = bed.tool(grokChat, "PostToolUse", "zalki__list_messages")
	if strings.Count(out, "[zalki message "+next.ID+"]") != 1 || strings.Contains(out, pending.ID) {
		t.Fatal("the later wake did not keep the two delivery receipts separate")
	}
	reply, err := bed.service.Reply(t.Context(), bus.ReplyRequest{Actor: bed.chat, Capability: key, MessageID: next.ID, Body: "received"})
	if err != nil || reply.ReplyTo != next.ID {
		t.Fatal("the later idle request did not get its linked reply", err)
	}
}

func TestAcknowledgementAllowsRearmOnlyAtTurnEndForItsOwnWake(t *testing.T) {
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", nil)
	key := bed.firstKey()
	earlier := bed.send("another message")
	bed.tool(grokChat, "PostToolUse", "read_file")
	h := bed.start(bed.code(key))
	bed.waitRunning(h)
	grokEvent(t, bed.store, grokChat, "Stop", nil)
	wake := bed.send("message that woke the chat")
	bed.end(h, "one-shot helper")
	bed.tool(grokChat, "PostToolUse", "zalki__list_messages")
	if _, err := bed.service.Ack(bed.chat, key, earlier.ID); err != nil {
		t.Fatal(err)
	}
	grokEvent(t, bed.store, grokChat, "Stop", nil)
	if got := bed.tool(grokChat, "PostToolUse", "read_file"); got != "" {
		t.Fatal("handling a different message released the re-arm")
	}
	if _, err := bed.service.Ack(bed.chat, key, wake.ID); err != nil {
		t.Fatal(err)
	}
	if got := bed.tool(grokChat, "PostToolUse", "zalki__ack_message"); got != "" {
		t.Fatal("acknowledgement alone interrupted the active turn with a re-arm")
	}
	grokEvent(t, bed.store, grokChat, "Stop", nil)
	bed.send("waiting at the turn boundary")
	if got := bed.tool(grokChat, "PostToolUse", "read_file"); !strings.Contains(got, "waiting at the turn boundary") || strings.Contains(got, "`listen`") {
		t.Fatal("the body at the next tool did not take priority over re-arm")
	}
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), false)
	if got := bed.tool(grokChat, "PostToolUse", "read_file"); got != "" {
		t.Fatal("the opportunity was offered more than once")
	}
}
