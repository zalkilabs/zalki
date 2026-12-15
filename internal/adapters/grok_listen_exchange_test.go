package adapters_test

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestListenKeepsMessagesQueuedUntilTheNextToolCall(t *testing.T) {
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", nil)
	key := keyInText.FindStringSubmatch(grokEvent(t, bed.store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__list_agents"}))
	if key == nil {
		t.Fatal("the first lookup did not return a key")
	}
	first := bed.send("already waiting").ID
	code, err := bed.service.IssueListenNonce(bed.chat, key[1])
	if err != nil || code == "" {
		t.Fatal("authenticated listen did not return a code", err)
	}
	second := bed.send("arrived during listen").ID
	if out := grokEvent(t, bed.store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__listen"}); out != "" {
		t.Fatal("the listen response was followed by hook context")
	}

	requireMessageStatus(t, bed, model.StatusPendingActivity, first, second)
	tool := map[string]any{"tool_name": "run_terminal_command"}
	out := grokEvent(t, bed.store, grokChat, "PostToolUse", tool)
	for _, id := range []string{first, second} {
		if strings.Count(out, "[zalki message "+id+"]") != 1 {
			t.Fatalf("the next hook did not deliver %s once", id)
		}
	}
	if strings.Contains(out, code) || strings.Contains(out, "grok-listen") {
		t.Fatal("message delivery carried a helper command")
	}
	requireMessageStatus(t, bed, model.StatusContextEmitted, first, second)
	later := grokEvent(t, bed.store, grokChat, "PostToolUse", tool)
	if strings.Contains(later, first) || strings.Contains(later, second) {
		t.Fatal("a later hook repeated a message")
	}
}

func requireMessageStatus(t *testing.T, bed *wakeBed, want model.DeliveryStatus, ids ...string) {
	t.Helper()
	for _, id := range ids {
		batch, err := (&bus.Service{Store: bed.store}).ReadMessages(bus.MessageQuery{Actor: bed.peerID, Capability: bed.peerKey, MessageID: id})
		if err != nil || len(batch.Messages) != 1 || batch.Messages[0].Status != want || batch.Messages[0].AcknowledgedAt != "" {
			t.Fatalf("message %s did not have expected status %s: %v", id, want, err)
		}
	}
}
