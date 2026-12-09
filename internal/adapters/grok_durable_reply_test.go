package adapters_test

import (
	"os"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestWakeFindsOnlyItsOwnDurableReplyWhenHistoryMissesAnUpdate(t *testing.T) {
	t.Run("recent reply", func(t *testing.T) { checkDurableWakeReply(t, false) })
	t.Run("reply outside recent events", func(t *testing.T) { checkDurableWakeReply(t, true) })
}

func checkDurableWakeReply(t *testing.T, delayed bool) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	key := b.firstKey()
	other := b.send("a different question")
	b.tool(grokChat, "PostToolUse", "read_file")
	h := b.start(b.code(key))
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	parent := b.send("the question that woke this helper")
	b.end(h, "first helper")
	if !strings.Contains(b.tool(grokChat, "PostToolUse", "zalki__list_messages"), parent.ID) {
		t.Fatal("the woken chat did not receive the original message")
	}
	path := historyFile(t, b)
	waiting := readHistoryBytes(t, path)
	reply := func(id, body string) {
		t.Helper()
		m, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: id, Body: body})
		if err != nil || m.ReplyTo != id {
			t.Fatal("the reply did not commit against the expected parent", err)
		}
	}
	reply(other.ID, "answer to the earlier question")
	if _, err := b.service.Ack(b.chat, key, parent.ID); err != nil {
		t.Fatal(err)
	}
	// Retain the journal exactly as committed. Restore only the listener state
	// an older writer would have left after those operations.
	if err := os.WriteFile(path, waiting, 0600); err != nil {
		t.Fatal(err)
	}
	if text := b.tool(grokChat, "PostToolUse", "read_file"); text != "" {
		t.Fatal("another parent's reply released an acknowledged wake during the turn")
	}
	acknowledged := readHistoryBytes(t, path)
	reply(parent.ID, "answer to the exact question")
	if err := os.WriteFile(path, acknowledged, 0600); err != nil {
		t.Fatal(err)
	}
	if delayed {
		for range 35 {
			_, _, err := b.store.Register("grok", model.NewUUID(), "/workspace", nil)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	requireWakeOffer(t, b.tool(grokChat, "PostToolUse", "read_file"), false)
	if b.tool(grokChat, "PostToolUse", "zalki__reply_message") != "" {
		t.Fatal("the same durable reply released two offers")
	}
}
