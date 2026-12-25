package model

import (
	"testing"
	"time"
)

var unconfirmedNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func attemptAgo(ago time.Duration) Message {
	at := unconfirmedNow.Add(-ago).Format(time.RFC3339Nano)
	return Message{Status: StatusAttempting, CreatedAt: at, History: OpenHistory(at)}
}

// The grace counts from the latest time the message became an attempt, and it ends at the exact limit.
func TestAnOpenAttemptIsUnconfirmedAtTheGraceLimit(t *testing.T) {
	const grace = 30 * time.Minute
	for name, test := range map[string]struct {
		msg  Message
		want bool
	}{
		"just before the limit": {attemptAgo(grace - time.Nanosecond), false},
		"at the limit":          {attemptAgo(grace), true},
		"long after":            {attemptAgo(48 * time.Hour), true},
		"a new message":         {attemptAgo(time.Second), false},
	} {
		if got := test.msg.UnconfirmedFor(grace, unconfirmedNow); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
	if attemptAgo(48*time.Hour).UnconfirmedFor(0, unconfirmedNow) {
		t.Error("a grace of zero must turn the rule off")
	}
}

// A message that a permission prompt held starts a new attempt when it is released: a long wait for
// the prompt does not count.
func TestTheGraceRestartsWhenAPermissionPromptReleasesTheMessage(t *testing.T) {
	at := func(ago time.Duration) string { return unconfirmedNow.Add(-ago).Format(time.RFC3339Nano) }
	msg := Message{Status: StatusAttempting, CreatedAt: at(5 * time.Hour), History: []HistoryEntry{
		{At: at(5 * time.Hour), Status: StatusAttempting},
		{At: at(5 * time.Hour), Status: StatusApprovalBlocked, Held: true},
		{At: at(5 * time.Minute), Status: StatusAttempting},
	}}
	if msg.UnconfirmedFor(30*time.Minute, unconfirmedNow) {
		t.Fatal("the clock did not restart at the release")
	}
	if !msg.UnconfirmedFor(30*time.Minute, unconfirmedNow.Add(26*time.Minute)) {
		t.Fatal("the new attempt must end 30 minutes after the release")
	}
	msg.History = nil
	if !msg.UnconfirmedFor(30*time.Minute, unconfirmedNow) {
		t.Fatal("a message without history counts from its creation")
	}
}

// Only a plain open attempt can be settled: an outcome, a receipt, an acknowledgement or a hold keeps it as it is.
func TestOnlyAnOpenAttemptIsSettledAsUnconfirmed(t *testing.T) {
	old := attemptAgo(24 * time.Hour)
	with := func(change func(*Message)) Message {
		msg := old
		change(&msg)
		return msg
	}
	for name, msg := range map[string]Message{
		"receipt":      with(func(m *Message) { m.Receipt = &Receipt{Status: StatusAttempting} }),
		"ack":          with(func(m *Message) { m.AcknowledgedAt = "2026-12-09T10:00:00Z" }),
		"held":         with(func(m *Message) { m.Held = true }),
		"submitted":    with(func(m *Message) { m.Status = StatusSubmitted }),
		"pending":      with(func(m *Message) { m.Status = StatusPendingActivity }),
		"unknown":      with(func(m *Message) { m.Status = StatusUnknownWrite }),
		"bad creation": with(func(m *Message) { m.CreatedAt, m.History = "soon", nil }),
	} {
		if msg.UnconfirmedFor(time.Minute, unconfirmedNow) {
			t.Errorf("%s: counted as unconfirmed", name)
		}
		if name != "bad creation" && msg.SettleUnconfirmed() == nil {
			t.Errorf("%s: settled", name)
		}
	}
	settled := old
	if err := settled.SettleUnconfirmed(); err != nil {
		t.Fatal(err)
	}
	last := settled.History[len(settled.History)-1]
	if settled.Status != StatusUnknownTimeout || last.Status != StatusUnknownTimeout || len(settled.History) != len(old.History)+1 ||
		settled.Receipt == nil || settled.Receipt.Error != UnconfirmedNote || settled.Receipt.Status != StatusUnknownTimeout || settled.TargetGeneration != old.TargetGeneration {
		t.Fatalf("settled message: %+v", settled)
	}
	if settled.SettleUnconfirmed() == nil {
		t.Fatal("a second settle must be refused")
	}
}

// A replacement ends only a delivery that has no outcome yet: an open attempt or a pending hook delivery.
// A final message is not changed, and the note says that the message may have arrived.
func TestAReplacementSettlesOnlyADeliveryWithNoOutcome(t *testing.T) {
	for name, test := range map[string]struct {
		msg     Message
		settled bool
	}{
		"open attempt":     {attemptAgo(time.Minute), true},
		"pending delivery": {Message{Status: StatusPendingActivity}, true},
		"submitted":        {Message{Status: StatusSubmitted}, false},
		"not sent":         {Message{Status: StatusNotSent}, false},
		"acknowledged":     {Message{Status: StatusPendingActivity, AcknowledgedAt: "2026-12-09T11:00:00Z"}, false},
		"held":             {Message{Status: StatusApprovalBlocked, Held: true}, false},
	} {
		err := test.msg.SettleReplacedByOwner()
		switch {
		case test.settled && (err != nil || test.msg.Status != StatusUnknownTimeout || test.msg.Receipt == nil || test.msg.Receipt.Error != ReplacedChatNote || test.msg.Held):
			t.Errorf("%s: settled as %+v (%v)", name, test.msg, err)
		case !test.settled && (err == nil || test.msg.Receipt != nil):
			t.Errorf("%s: was settled: %+v (%v)", name, test.msg, err)
		}
	}
}
