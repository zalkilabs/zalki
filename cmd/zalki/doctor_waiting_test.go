package main

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
)

// Doctor names the messages that wait for a chat that cannot read them now, with one next step each,
// and says nothing when none wait.
func TestDoctorNamesMessagesThatWaitForAChatThatCannotReadThem(t *testing.T) {
	if got := waitingChecks(bus.WaitingMessageCounts{}); len(got) != 0 {
		t.Fatalf("a check without waiting messages: %+v", got)
	}
	got := waitingChecks(bus.WaitingMessageCounts{Closed: 1, Earlier: 3, Unconfirmed: 4})
	if len(got) != 3 {
		t.Fatalf("checks %+v", got)
	}
	if got[0].Name != "1 message waits for a closed chat" || got[0].Fix != "resume that chat" || got[0].Status != checkNote {
		t.Fatalf("closed: %+v", got[0])
	}
	if got[1].Name != "3 messages wait for an earlier start of a chat" || got[1].Fix != "run zalki prune" || got[1].Status != checkNote {
		t.Fatalf("earlier: %+v", got[1])
	}
	if got[2].Name != "4 messages could not be confirmed" || got[2].Fix != "run zalki prune" || got[2].Status != checkNote {
		t.Fatalf("unconfirmed: %+v", got[2])
	}
}
