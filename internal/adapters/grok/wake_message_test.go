package grok

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestWakeOutputMustSucceedBeforeItsTurnCanRearm(t *testing.T) {
	for _, outcome := range []struct {
		name      string
		event     agent.ListenerMessageEvent
		wantOffer bool
	}{
		{"written", agent.ListenerWakePrinted, true},
		{"write_failed", agent.ListenerWakeAborted, false},
	} {
		t.Run(outcome.name, func(t *testing.T) {
			checkWakeWriteOutcome(t, outcome.event, outcome.wantOffer)
		})
	}
}

func checkWakeWriteOutcome(t *testing.T, outcome agent.ListenerMessageEvent, wantOffer bool) {
	t.Helper()
	a := New()
	h := &fakeHost{state: encodeState(chatState{Identity: issued}), listenerState: wakeCycle{Phase: wakeCodeIssued}.encode()}
	id := model.NewUUID()
	event := func(parent string, e agent.ListenerMessageEvent) {
		t.Helper()
		next, err := a.ListenerMessage(model.SessionView{ListenerState: h.listenerState}, parent, e)
		if err != nil {
			t.Fatal(err)
		}
		if next != nil {
			h.listenerState = next
		}
	}
	boundary := func() {
		t.Helper()
		if err := a.finishWakeTurn(h, false); err != nil {
			t.Fatal(err)
		}
	}
	offer := func() bool {
		t.Helper()
		var out bytes.Buffer
		if err := a.writeListenOffer(h, toolDone, &out); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(out.String(), "`listen`")
	}
	event(id, agent.ListenerWakePreparing)
	event(model.NewUUID(), agent.ListenerMessageAcknowledged)
	boundary()
	if readCycle(h.listenerState).AfterPrint != wakeWaiting {
		t.Fatal("an unrelated acknowledgement earned turn credit")
	}
	event(id, agent.ListenerMessageAcknowledged)
	boundary()
	if offer() {
		t.Fatal("an unfinished write offered another helper")
	}
	event(id, outcome)
	if offer() != wantOffer || offer() {
		t.Fatal("the write outcome did not control the one re-arm offer")
	}
}
