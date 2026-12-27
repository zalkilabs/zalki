package grok

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// lapsedHost is a fake host whose chat has a start code that ran out, or a helper that runs.
type lapsedHost struct {
	*fakeHost
	expired, running bool
}

func (h lapsedHost) ApplyLifecycle(policy func(model.SessionView) (agent.LifecycleChange, error)) error {
	change, err := policy(model.SessionView{
		Actor: "grok:x", Kind: "grok", AdapterState: h.state, ListenerState: h.listenerState,
		ListenerStartExpired: h.expired, ListenerRunning: h.running,
	})
	if err == nil && change.ListenerState != nil {
		h.listenerState = change.ListenerState
	}
	return err
}

func issuedHost(cycle wakeCycle) lapsedHost {
	return lapsedHost{fakeHost: &fakeHost{state: encodeState(chatState{Identity: issued}), listenerState: cycle.encode()}, expired: true}
}

func offerOnce(t *testing.T, a Adapter, h lapsedHost) bool {
	t.Helper()
	var out bytes.Buffer
	if err := a.writeListenOffer(h, toolDone, &out); err != nil {
		t.Fatal(err)
	}
	return strings.Contains(out.String(), "`listen`")
}

func TestAPromptOffersAnExpiredStartCodeAgainOnceForTheChat(t *testing.T) {
	a := New()
	h := issuedHost(wakeCycle{Phase: wakeCodeIssued})
	if offerOnce(t, a, h) {
		t.Fatal("a tool call offered the setup while the start code was only expired")
	}
	if err := beginTurn(h); err != nil {
		t.Fatal(err)
	}
	if got := readCycle(h.listenerState); got != (wakeCycle{Phase: wakeEligible, Reoffered: true}) {
		t.Fatalf("the prompt left %+v", got)
	}
	if !offerOnce(t, a, h) {
		t.Fatal("the next tool call did not offer the setup")
	}
	if offerOnce(t, a, h) {
		t.Fatal("one turn got two offers")
	}
	next, err := a.PrepareListenerStart(model.SessionView{AdapterState: h.state, ListenerState: h.listenerState}, false)
	if err != nil {
		t.Fatal(err)
	}
	h.listenerState = next
	if got := readCycle(h.listenerState); got != (wakeCycle{Phase: wakeCodeIssued, Reoffered: true}) {
		t.Fatalf("the second start code left %+v", got)
	}
	before := string(h.listenerState)
	for range 3 {
		if err := beginTurn(h); err != nil {
			t.Fatal(err)
		}
		if string(h.listenerState) != before || offerOnce(t, a, h) {
			t.Fatal("a second expired code was offered again")
		}
	}
}

func TestAPromptLeavesEveryOtherStateAlone(t *testing.T) {
	message := model.NewUUID()
	for _, c := range []struct {
		name    string
		cycle   wakeCycle
		expired bool
		running bool
	}{
		{"code still valid", wakeCycle{Phase: wakeCodeIssued}, false, false},
		{"helper runs", wakeCycle{Phase: wakeCodeIssued}, true, true},
		{"offered before", wakeCycle{Phase: wakeCodeIssued, Reoffered: true}, true, false},
		{"stopped", wakeCycle{Phase: wakeStopped}, true, false},
		{"offer not answered", wakeCycle{Phase: wakeOffered}, true, false},
		{"eligible", wakeCycle{Phase: wakeEligible}, true, false},
		{"ready", wakeCycle{Phase: wakeReady}, true, false},
		{"interrupted", wakeCycle{Phase: wakeInterrupted}, true, false},
		{"waiting", wakeCycle{Phase: wakeWaiting, MessageID: message}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := issuedHost(c.cycle)
			h.expired, h.running = c.expired, c.running
			before := string(h.listenerState)
			if err := beginTurn(h); err != nil {
				t.Fatal(err)
			}
			if string(h.listenerState) != before {
				t.Fatalf("the prompt changed %s into %s", before, h.listenerState)
			}
		})
	}
}

func TestAPromptStillMakesAnAcknowledgedChatReady(t *testing.T) {
	h := issuedHost(wakeCycle{Phase: wakeAcknowledged, MessageID: model.NewUUID()})
	h.expired = false
	if err := beginTurn(h); err != nil {
		t.Fatal(err)
	}
	if got := readCycle(h.listenerState); got != (wakeCycle{Phase: wakeReady}) {
		t.Fatalf("the prompt left %+v", got)
	}
}

func TestOnlyAPromptMakesAnExpiredStartCodeEligible(t *testing.T) {
	a := New()
	h := issuedHost(wakeCycle{Phase: wakeCodeIssued})
	before := string(h.listenerState)
	if err := a.finishWakeTurn(h, false); err != nil || string(h.listenerState) != before {
		t.Fatalf("a turn end changed %s into %s (%v)", before, h.listenerState, err)
	}
	if err := a.finishWakeTurn(h, true); err != nil {
		t.Fatal(err)
	}
	if got := readCycle(h.listenerState); got != (wakeCycle{Phase: wakeStopped}) {
		t.Fatalf("an interrupt left %+v", got)
	}
	if err := beginTurn(h); err != nil || offerOnce(t, a, h) {
		t.Fatal("a refused setup was offered again")
	}
}

func TestTheReofferedMarkIsOnlyValidWhileAnOfferIsMade(t *testing.T) {
	message := model.NewUUID()
	for _, c := range []struct {
		cycle wakeCycle
		ok    bool
	}{
		{wakeCycle{Phase: wakeEligible, Reoffered: true}, true},
		{wakeCycle{Phase: wakeOffered, Reoffered: true}, true},
		{wakeCycle{Phase: wakeCodeIssued, Reoffered: true}, true},
		{wakeCycle{Phase: wakeStopped, Reoffered: true}, false},
		{wakeCycle{Phase: wakeReady, Reoffered: true}, false},
		{wakeCycle{Phase: wakeInterrupted, Reoffered: true}, false},
		{wakeCycle{Phase: wakeWaiting, MessageID: message, Reoffered: true}, false},
		{wakeCycle{Phase: wakePrinting, MessageID: message, AfterPrint: wakeWaiting, Reoffered: true}, false},
		{wakeCycle{Phase: wakeCodeIssued}, true},
	} {
		got := readCycle(c.cycle.encode()) == c.cycle
		if got != c.ok {
			t.Errorf("%+v: accepted = %v, want %v", c.cycle, got, c.ok)
		}
	}
	var old wakeCycle
	if err := json.Unmarshal([]byte(`{"phase":"code_issued"}`), &old); err != nil || old.Reoffered {
		t.Fatal("a state from an earlier build is not 'not offered again'")
	}
	if got := readCycle(json.RawMessage(`{"phase":"code_issued"}`)); got != (wakeCycle{Phase: wakeCodeIssued}) {
		t.Fatalf("a state from an earlier build was read as %+v", got)
	}
}
