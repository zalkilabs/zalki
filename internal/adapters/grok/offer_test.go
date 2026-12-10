package grok

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestFirstOfferNeedsKnownHistoryAndIsSpentOnce(t *testing.T) {
	host := &fakeHost{state: encodeState(chatState{Identity: unclaimed})}
	adapter := New()
	var out bytes.Buffer
	write := func() string {
		t.Helper()
		out.Reset()
		if err := adapter.writeListenOffer(host, toolDone, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := write(); got != "" {
		t.Fatal("a chat with no known process received a setup offer")
	}
	host.listenerState = adapter.InitialListenerState()
	if got := write(); !strings.Contains(got, "`list_agents`") {
		t.Fatal("the first process did not get the keyless setup offer")
	}
	if got := write(); got != "" {
		t.Fatal("a process received two setup offers")
	}
	host.listenerState = nil
	if got := write(); got != "" || host.offers != 0 || host.claims != 0 {
		t.Fatal("lost history must not produce credentials or offers")
	}
	if _, err := adapter.PrepareListenerStart(model.SessionView{AdapterState: host.state}, false); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatal("an unclaimed registration could issue a start code")
	}
}

type missingFirstKey struct{ *fakeHost }

func (h missingFirstKey) ClaimRecovery(policy func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	_, err := policy(model.SessionView{AdapterState: h.state})
	return agent.RecoveryGrant{}, err
}

func TestAFirstLookupWithoutAKeyStopsAndLeavesIncomingBodiesAvailable(t *testing.T) {
	h := missingFirstKey{&fakeHost{listenerState: New().InitialListenerState()}}
	var out bytes.Buffer
	if err := New().writeListenOffer(h, toolDone, &out); err != nil || out.Len() == 0 {
		t.Fatal("the keyless chat got no first offer", err)
	}
	out.Reset()
	if err := New().afterToolCall(h, toolEvent("zalki__list_agents"), "grok:x", &out); err != nil || out.Len() != 0 {
		t.Fatal("a lookup with no grant wrote a key or instructions", err)
	}
	if readCycle(h.listenerState).Phase != wakeStopped {
		t.Fatal("a successful lookup without a grant left setup open")
	}
	const messageBody = "waiting message"
	h.pending = messageBody
	if err := New().afterToolCall(h, toolEvent("read_file"), "grok:x", &out); err != nil || !strings.Contains(out.String(), messageBody) {
		t.Fatal("a pending message did not reach the next normal tool", err)
	}
	if strings.Contains(out.String(), "private key") || strings.Contains(out.String(), "`listen`") || h.offers != 0 {
		t.Fatal("delivery tried to replace the missing grant")
	}
	out.Reset()
	if err := New().afterToolCall(h, toolEvent("read_file"), "grok:x", &out); err != nil || out.Len() != 0 {
		t.Fatal("the next empty tool repeated setup", err)
	}
}
