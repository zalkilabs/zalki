package mcpserver

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// Every client that can end a delivery in "unknown" tells the sender what to do
// (check later, do not blindly resend) and tells the receiver to ACK a message it
// can see. The sentences are the adapters' own, read from the real registry.
func TestEveryClientHasGuidanceForAnUnknownDeliveryResult(t *testing.T) {
	store, err := bus.NewStore(t.TempDir(), adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	service := &bus.Service{Store: store}
	for _, test := range []struct{ kind, where, label string }{
		{"claude", "Claude session", "Claude"}, {"codex", "Codex thread", "Codex"},
		{"cursor", "Cursor chat", "Cursor"}, {"antigravity", "Antigravity chat", "Antigravity"},
	} {
		for _, status := range []model.DeliveryStatus{model.StatusUnknownWrite, model.StatusUnknownTimeout} {
			t.Run(test.kind+"/"+string(status), func(t *testing.T) {
				checkUncertainGuidance(t, service.UncertainDelivery, test.kind, test.where, test.label, status)
			})
		}
	}
}

func checkUncertainGuidance(t *testing.T, notes uncertainNotes, kind, where, label string, status model.DeliveryStatus) {
	t.Helper()
	msg := model.Message{ID: model.NewUUID(), From: "codex:" + model.NewUUID(), To: kind + ":" + model.NewUUID(), Status: status}
	sender := uncertaintyText(msg, msg.From, false, notes)
	if !strings.Contains(sender, "ask the receiver to ACK it, and do not resend it without checking") || !strings.Contains(sender, msg.ID) {
		t.Fatalf("sender text: %q", sender)
	}
	receiver := uncertaintyText(msg, msg.To, true, notes)
	for _, want := range []string{"may already be in your " + where, "If you can see it, ACK it", "Sending another copy may duplicate it", msg.ID} {
		if !strings.Contains(receiver, want) {
			t.Fatalf("receiver text lacks %q: %q", want, receiver)
		}
	}
	msg.AcknowledgedAt = "2026-11-29T12:00:00Z"
	acknowledged := uncertaintyText(msg, msg.From, true, notes)
	if want := "The receiver ACKed message " + msg.ID + ", but " + label + " did not confirm the earlier delivery attempt."; acknowledged != want {
		t.Fatalf("acknowledged text: %q", acknowledged)
	}
}
