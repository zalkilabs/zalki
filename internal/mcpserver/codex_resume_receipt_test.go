package mcpserver

import (
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestCodexResumeQueueReceiptAndHistory(t *testing.T) {
	const target = "codex:00000000-0000-4000-8000-000000000031"
	const note = "The Codex chat is not loaded right now. The message waits until the chat is resumed."
	at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	service := limitsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{
		{ID: target, State: model.StateBusy, UpdatedAt: at},
	}}, limits: bus.SessionLimits{BusyStaleAfter: time.Minute}}
	message := model.Message{To: target, Status: model.StatusSubmitted, BusyDelivery: model.DeliveryNextTurn,
		Receipt: &model.Receipt{Status: model.StatusSubmitted, Output: model.CodexResumeQueueNote},
		History: []model.HistoryEntry{{Status: model.StatusAttempting, At: at}, {Status: model.StatusSubmitted, At: at}},
	}
	receipt, err := sentReceipt(service, toolArgs{})(message, nil)
	if err != nil || receipt.State != stateQueued || receipt.Note != note || receipt.Error != "" {
		t.Fatalf("receipt=%+v err=%v, want queued with %q", receipt, err, note)
	}
	steps := historySteps(message)
	if len(steps) != 2 || steps[0].event != "created" || steps[1].event != "queued" {
		t.Fatalf("history = %+v, want created then queued", steps)
	}
	message.AcknowledgedAt = at
	read, err := sentReceipt(service, toolArgs{})(message, nil)
	if err != nil || read.State != stateRead || read.Note != "" {
		t.Fatalf("acknowledged receipt=%+v err=%v, want read without a wait note", read, err)
	}
}

func TestCodexResumeQueueNoteDoesNotChangeOtherOutcomes(t *testing.T) {
	const target = "codex:00000000-0000-4000-8000-000000000032"
	const refusal = "The Codex chat is not loaded right now. The queue fallback is off, so the message was not sent."
	for _, test := range []struct {
		name  string
		value model.Receipt
		state DeliveryState
	}{
		{"loaded", model.Receipt{Status: model.StatusSubmitted, Output: "started_idle_turn"}, stateDelivered},
		{"normal queue", model.Receipt{Status: model.StatusSubmitted, Output: "Queued message fixture"}, stateDelivered},
		{"queue off", model.Receipt{Status: model.StatusNotSent, Error: refusal}, stateFailed},
		{"queue failed", model.Receipt{Status: model.StatusCommandFailed, Error: "exit status 1"}, stateFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			message := model.Message{To: target, Status: test.value.Status, Receipt: &test.value}
			receipt, err := ackReceipt(message, nil, codexNotes)
			if err != nil || receipt.State != test.state || receipt.Note != "" || receipt.Error != test.value.Error {
				t.Fatalf("receipt=%+v err=%v, want %q with error %q", receipt, err, test.state, test.value.Error)
			}
		})
	}
}

func TestCodexResumeQueueNoteIgnoresOtherClients(t *testing.T) {
	message := model.Message{
		To: "claude:00000000-0000-4000-8000-000000000033", Status: model.StatusSubmitted,
		Receipt: &model.Receipt{Status: model.StatusSubmitted, Output: model.CodexResumeQueueNote},
	}
	receipt, err := ackReceipt(message, nil, codexNotes)
	if err != nil || receipt.State != stateDelivered || receipt.Note != "" {
		t.Fatalf("receipt=%+v err=%v, want delivered without a resume note", receipt, err)
	}
}
