package mcpserver

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

const wakeSentence = "you have woken this chat 20 times in the last hour (the limit is 20)"

// A message that a chat reads from its hooks is stored without a wake when it is
// over a wake limit; the sender sees why in the note, after the state note.
func TestSendReceiptNoteSaysTheMessageWaitsWithoutAWake(t *testing.T) {
	service, to := namedFixture()
	deferred := model.Message{ID: model.NewUUID(), To: to, Status: model.StatusPendingActivity, WakeNote: "Stored without waking: " + wakeSentence + ". It gets the message when it next runs."}
	receipt, err := sentReceipt(service, toolArgs{})(deferred, nil)
	state := pendingActivityNote(deferred)
	if err != nil || receipt.Note != state+" "+deferred.WakeNote || len(receipt.Warnings) != 0 || receipt.State != stateQueued {
		t.Fatalf("receipt %+v, %v", receipt, err)
	}
	plain := model.Message{ID: model.NewUUID(), To: to, Status: model.StatusPendingActivity}
	if receipt, _ := sentReceipt(service, toolArgs{})(plain, nil); receipt.Note != pendingActivityNote(plain) {
		t.Fatalf("a message with no wake note changed its note: %q", receipt.Note)
	}
}

// The wake sentence never replaces another note or warning: with none, one or
// both present, the sender sees each fact, the older one first.
func TestWakeNoteKeepsEveryOtherNoteAndWarning(t *testing.T) {
	const stale = "Target busy; delivery at the next hook. It shows no activity for 5h."
	const wake = "Delivered, but " + wakeSentence + ". If you and this chat keep answering each other, stop."
	const other = "another live session has the same name"
	cases := []struct {
		name         string
		status       model.DeliveryStatus
		note, wake   string
		warnings     []string
		wantNote     string
		wantWarnings []string
	}{
		{"none", model.StatusTransportWritten, stale, "", nil, stale, nil},
		{"wake only, delivered", model.StatusTransportWritten, "", wake, nil, "", []string{wake}},
		{"stale note and wake, delivered", model.StatusTransportWritten, stale, wake, nil, stale, []string{wake}},
		{"other warning and wake, delivered", model.StatusTransportWritten, "", wake, []string{other}, "", []string{other, wake}},
		{"state note only, waiting", model.StatusPendingActivity, "waits", "", nil, "waits", nil},
		{"wake only, waiting", model.StatusPendingActivity, "", "over", nil, "over", nil},
		{"state note and wake, waiting", model.StatusPendingActivity, "waits", "over", nil, "waits over", nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			receipt := DeliveryReceipt{MessageReceipt: MessageReceipt{Note: test.note}, Warnings: append([]string(nil), test.warnings...)}
			got := withWakeNote(receipt, model.Message{Status: test.status, WakeNote: test.wake})
			if got.Note != test.wantNote || strings.Join(got.Warnings, "|") != strings.Join(test.wantWarnings, "|") {
				t.Fatalf("note %q warnings %q, want note %q warnings %q", got.Note, got.Warnings, test.wantNote, test.wantWarnings)
			}
		})
	}
}

// A message to a chat that cannot be held back is delivered; the sender gets a warning.
func TestSendReceiptWarnsWhenANativeMessageWasOverAWakeLimit(t *testing.T) {
	service, to := namedFixture()
	note := "Delivered, but " + wakeSentence + ". If you and this chat keep answering each other, stop."
	msg := model.Message{ID: model.NewUUID(), To: to, Status: model.StatusTransportWritten, WakeNote: note}
	receipt, err := sentReceipt(service, toolArgs{})(msg, nil)
	if err != nil || len(receipt.Warnings) != 1 || receipt.Warnings[0] != note || receipt.State != stateDelivered {
		t.Fatalf("receipt %+v, %v", receipt, err)
	}
	if strings.Contains(receipt.Note, "woken") {
		t.Fatalf("the warning is also in the note: %q", receipt.Note)
	}
}
