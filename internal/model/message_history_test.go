package model

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func historyText(msg Message) string {
	parts := make([]string, 0, len(msg.History))
	for _, entry := range msg.History {
		text := string(entry.Status)
		if entry.Held {
			text += "+held"
		}
		if entry.Acknowledged {
			text += "+acknowledged"
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

func TestHistoryHasOneEntryForEachChange(t *testing.T) {
	msg := Message{ID: "id", Status: StatusAttempting, History: OpenHistory("t0")}
	steps := []struct {
		name string
		run  func() error
		want string
	}{
		{"hold", msg.Hold, "attempting not_sent_pending_approval+held"},
		{"release to attempting", func() error { return msg.ReleaseHeld(StatusAttempting) }, "attempting not_sent_pending_approval+held attempting"},
		{"submitted", func() error { return msg.ApplyReceipt(Receipt{Status: StatusSubmitted}) }, "attempting not_sent_pending_approval+held attempting submitted"},
		{"same status again", func() error { return msg.ApplyReceipt(Receipt{Status: StatusSubmitted}) }, "attempting not_sent_pending_approval+held attempting submitted"},
	}
	for _, step := range steps {
		if err := step.run(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := historyText(msg); got != step.want {
			t.Fatalf("%s: history = %q, want %q", step.name, got, step.want)
		}
	}
	if !msg.Acknowledge("t9") || historyText(msg) != "attempting not_sent_pending_approval+held attempting submitted submitted+acknowledged" {
		t.Fatalf("acknowledge: %q", historyText(msg))
	}
	if msg.Acknowledge("t10") || msg.AcknowledgedAt != "t9" || len(msg.History) != 5 {
		t.Fatalf("a second acknowledge changed the message: %+v", msg)
	}
}

func TestHistoryHookPathsAndFinalRefusal(t *testing.T) {
	msg := Message{ID: "id", Status: StatusAttempting}
	if err := msg.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := msg.ReleaseHeld(StatusPendingActivity); err != nil {
		t.Fatal(err)
	}
	if err := msg.EmitContext(); err != nil {
		t.Fatal(err)
	}
	if err := msg.EmitContext(); err != nil {
		t.Fatal(err)
	}
	if got, want := historyText(msg), "not_sent_pending_approval+held pending_next_activity hook_context_emitted"; got != want {
		t.Fatalf("history = %q, want %q", got, want)
	}
	held := Message{ID: "id2", Status: StatusAttempting}
	if err := held.Hold(); err != nil {
		t.Fatal(err)
	}
	if err := held.SettleNotSent(CodeUnavailable, "gone"); err != nil {
		t.Fatal(err)
	}
	if got, want := historyText(held), "not_sent_pending_approval+held not_sent"; got != want {
		t.Fatalf("history = %q, want %q", got, want)
	}
}

func TestHistoryIsUnchangedByARefusedChange(t *testing.T) {
	msg := Message{ID: "id", Status: StatusNotSent, History: OpenHistory("t0")}
	if err := msg.ApplyReceipt(Receipt{Status: StatusSubmitted}); err == nil {
		t.Fatal("a final refusal must not change status")
	}
	if err := msg.ReleaseHeld(StatusAttempting); err == nil {
		t.Fatal("only a held message may be released")
	}
	if len(msg.History) != 1 || msg.Status != StatusNotSent {
		t.Fatalf("a refused change left %+v", msg)
	}
}

func TestHistoryDropsTheOldestMiddleEntryWhenFull(t *testing.T) {
	msg := Message{ID: "id", Status: StatusAttempting, History: OpenHistory("first")}
	for i := range 40 {
		msg.addHistory(HistoryEntry{At: fmt.Sprintf("m%02d", i), Status: StatusSubmitted})
	}
	msg.addHistory(HistoryEntry{At: "last", Status: StatusSubmitted, Acknowledged: true})
	got := make([]string, 0, len(msg.History))
	for _, entry := range msg.History {
		got = append(got, entry.At)
	}
	want := []string{"first"}
	for i := 26; i < 40; i++ {
		want = append(want, fmt.Sprintf("m%02d", i))
	}
	want = append(want, "last")
	if strings.Join(got, " ") != strings.Join(want, " ") || len(got) != maxHistory {
		t.Fatalf("history = %v, want %v", got, want)
	}
}

func TestHistoryOfACopyNeverChangesTheOriginal(t *testing.T) {
	for _, size := range []int{3, maxHistory} {
		original := Message{ID: "id", Status: StatusSubmitted, History: make([]HistoryEntry, size, maxHistory+4)}
		for i := range original.History {
			original.History[i] = HistoryEntry{At: fmt.Sprintf("e%02d", i), Status: StatusSubmitted}
		}
		before := append([]HistoryEntry(nil), original.History...)
		first, second := original, original
		first.Acknowledge("first")
		second.addHistory(HistoryEntry{At: "second", Status: StatusSubmitted})
		if !slices.Equal(original.History, before) {
			t.Fatalf("size %d: a copy changed the original: %+v", size, original.History)
		}
		if first.History[len(first.History)-1].At != "first" || second.History[len(second.History)-1].At != "second" {
			t.Fatalf("size %d: two copies share their last entry: %+v %+v", size, first.History, second.History)
		}
	}
}

func TestHistoryEncodingIsOptional(t *testing.T) {
	plain, err := json.Marshal(Message{ID: "id", Status: StatusSubmitted})
	if err != nil || strings.Contains(string(plain), "history") {
		t.Fatalf("a record without history must not write the key: %s %v", plain, err)
	}
	var old Message
	if err := json.Unmarshal([]byte(`{"schema":1,"id":"id","status":"submitted"}`), &old); err != nil || old.History != nil {
		t.Fatalf("an older record must read without history: %+v %v", old, err)
	}
	msg := Message{ID: "id", Status: StatusSubmitted, History: []HistoryEntry{{At: "a", Status: StatusAttempting}, {At: "b", Status: StatusSubmitted, Acknowledged: true}}}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var back Message
	if err := json.Unmarshal(raw, &back); err != nil || historyText(back) != "attempting submitted+acknowledged" {
		t.Fatalf("round trip: %s %+v %v", raw, back, err)
	}
	if !strings.Contains(string(raw), `"history":[{"at":"a","status":"attempting"},{"at":"b","status":"submitted","acknowledged":true}]`) {
		t.Fatalf("history wire shape: %s", raw)
	}
}
