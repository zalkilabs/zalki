package adapters_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestSwitchingBackInTheSameProcessKeepsTheGrokListener(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	b, key, h := armedChatForSwitch(t, other)
	before := adapterTestSession(t, b.store, b.chat)
	grokEvent(t, b.store, other, "SessionStart", map[string]any{"source": "load"})
	second := adapterTestSession(t, b.store, "grok:"+other)
	if second.Owner == nil || before.Owner == nil || *second.Owner != *before.Owner || second.Listener != nil {
		t.Fatal("the other chat was not a separate registration in the same process")
	}
	reload := grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "load"})
	after := adapterTestSession(t, b.store, b.chat)
	checkListenerAfterSwitch(t, b, before, after, reload)
	if out := b.tool(grokChat, "PostToolUse", "read_file"); out != "" {
		t.Fatal("the first tool after switching produced another offer")
	}
	requireHeldGrokSendWithoutWrites(t, b)
	useGrokChatThroughMCP(t, b, key)
	checkListenerAfterSwitch(t, b, before, adapterTestSession(t, b.store, b.chat), "")
	grokEvent(t, b.store, grokChat, "Stop", nil)
	verifyWakeAndReplyAfterSwitch(t, b, h, key, other)
}

func armedChatForSwitch(t *testing.T, others ...string) (*wakeBed, string, helper) {
	t.Helper()
	b := newWakeBed(t, append([]string{grokChat}, others...)...)
	grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "new"})
	key := b.firstKey()
	h := b.start(b.code(key))
	b.waitRunning(h)
	grokEvent(t, b.store, grokChat, "Stop", nil)
	return b, key, h
}

func checkListenerAfterSwitch(t *testing.T, b *wakeBed, before, after model.Session, reload string) {
	t.Helper()
	if before.Listener == nil || after.Listener == nil || *before.Listener != *after.Listener {
		t.Fatal("the same chat lost its live listener when it came back on screen")
	}
	if before.Generation != after.Generation || before.KeyHash != after.KeyHash || !bytes.Equal(before.AdapterState, after.AdapterState) {
		t.Fatal("the reload changed the registration or its adapter state")
	}
	if !listenerDiagnostic(t, b.store, b.chat).Receive.IdleWake {
		t.Fatal("the returning chat did not have idle wake")
	}
	if strings.Contains(reload, "`listen`") || startCodeInText.MatchString(reload) || keyInText.MatchString(reload) {
		t.Fatal("a live helper was offered again")
	}
}

func verifyWakeAndReplyAfterSwitch(t *testing.T, b *wakeBed, h helper, key, other string) {
	t.Helper()
	msg := b.send("request for the returning chat")
	if msg.Status != model.StatusWakeWritten || !strings.HasPrefix(b.end(h, "returning chat helper"), "A Zalki message is waiting.") {
		t.Fatal("the listener did not wake for the returning chat's message")
	}
	if out := b.tool(other, "PostToolUse", "read_file"); strings.Contains(out, msg.ID) {
		t.Fatal("another chat received the message")
	}
	out := b.tool(grokChat, "PostToolUse", "zalki__list_messages")
	if strings.Count(out, "[zalki message "+msg.ID+"]") != 1 {
		t.Fatal("the returning chat did not get exactly one body")
	}
	if out := b.tool(grokChat, "PostToolUse", "read_file"); strings.Contains(out, msg.ID) {
		t.Fatal("a later hook repeated the body")
	}
	checkReturningChatReply(t, b, key, msg.ID)
}

func checkReturningChatReply(t *testing.T, b *wakeBed, key, id string) {
	t.Helper()
	for range 2 {
		msg, err := b.service.Reply(t.Context(), bus.ReplyRequest{Actor: b.chat, Capability: key, MessageID: id, Body: "answer"})
		if err != nil || msg.ReplyTo != id {
			t.Fatal("reply did not link to the original message", err)
		}
	}
	batch, err := (&bus.Service{Store: b.store}).ReadMessages(bus.MessageQuery{Actor: b.peerID, Capability: b.peerKey, History: true})
	if err != nil {
		t.Fatal(err)
	}
	replies := 0
	for _, msg := range batch.Messages {
		if msg.ReplyTo != id {
			continue
		}
		if msg.From != b.chat {
			t.Fatal("another chat replied to this message")
		}
		replies++
	}
	if replies != 1 {
		t.Fatalf("the returning chat recorded %d replies, want one", replies)
	}
}

func TestReloadDropsALiveGrokListenerForADifferentProcess(t *testing.T) {
	b, _, h := armedChatForSwitch(t)
	previous := adapterTestSession(t, b.store, b.chat)
	pid := loadInAnotherGrokProcess(t, b)
	current := adapterTestSession(t, b.store, b.chat)
	if previous.Generation != current.Generation || current.Owner == nil || current.Owner.PID != pid {
		t.Fatal("the reload did not keep the registration under the new owner")
	}
	requireDroppedGrokListener(t, b, h, current)
}

func TestNewGenerationDropsTheOldGrokListener(t *testing.T) {
	b, _, h := armedChatForSwitch(t)
	previous := adapterTestSession(t, b.store, b.chat)
	grokEvent(t, b.store, grokChat, "SessionEnd", nil)
	grokEvent(t, b.store, grokChat, "SessionStart", map[string]any{"source": "load"})
	current := adapterTestSession(t, b.store, b.chat)
	if previous.Generation == current.Generation || current.Retired {
		t.Fatal("the reload did not create a fresh registration")
	}
	requireDroppedGrokListener(t, b, h, current)
}

func requireDroppedGrokListener(t *testing.T, b *wakeBed, h helper, current model.Session) {
	t.Helper()
	if current.Listener != nil || listenerDiagnostic(t, b.store, b.chat).Receive.IdleWake {
		t.Fatal("the reloaded chat inherited a listener that it cannot use")
	}
	h.cancel()
	b.end(h, "old helper")
}
