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
	if got := write(); !strings.Contains(got, "`list_agents`") || !strings.Contains(got, "The user decides") || strings.Index(got, "The user decides") > strings.Index(got, "`list_agents`") {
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

func TestSetupFailuresDoNotReopenAnAlreadyStoppedCycle(t *testing.T) {
	h := &fakeHost{state: encodeState(chatState{Identity: issued}), listenerState: wakeCycle{Phase: wakeStopped}.encode()}
	before := append([]byte(nil), h.listenerState...)
	for _, tool := range []string{listenTool, "zalki__list_agents"} {
		event := toolEvent(tool)
		event.NativeEvent = toolFailed
		var out bytes.Buffer
		if err := New().afterToolCall(h, event, "grok:x", &out); err != nil || out.Len() != 0 || !bytes.Equal(before, h.listenerState) {
			t.Fatal("a failed setup call revived an already stopped cycle", err)
		}
	}
	if _, err := New().PrepareListenerStart(model.SessionView{AdapterState: h.state, ListenerState: h.listenerState}, false); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("automatic Listen revived an already stopped cycle")
	}
	if h.claims != 0 || h.offers != 0 {
		t.Fatal("a stopped cycle claimed credentials or repeated setup")
	}
}

type offerBetweenSetupDecisions struct {
	*fakeHost
	passes int
}

func (h *offerBetweenSetupDecisions) ApplyLifecycle(policy func(model.SessionView) (agent.LifecycleChange, error)) error {
	h.passes++
	if h.passes == 2 {
		// Another successful post-tool hook can publish its offer after the
		// first decision unlocks, before a second decision takes the lock.
		h.listenerState = wakeCycle{Phase: wakeOffered}.encode()
	}
	return h.fakeHost.ApplyLifecycle(policy)
}

func TestFailedSetupDecisionUsesOneLifecyclePass(t *testing.T) {
	for _, tool := range []string{listenTool, "zalki__list_agents"} {
		t.Run(tool, func(t *testing.T) {
			h := &offerBetweenSetupDecisions{fakeHost: &fakeHost{listenerState: New().InitialListenerState()}}
			event := toolEvent(tool)
			event.NativeEvent = toolFailed
			var out bytes.Buffer
			if err := New().afterToolCall(h, event, "grok:x", &out); err != nil {
				t.Fatal(err)
			}
			if h.passes != 1 || readCycle(h.listenerState).Phase == wakeStopped {
				t.Fatal("a second setup decision could spend an intervening fresh offer")
			}
		})
	}
}

type offerDuringFailedClaim struct{ *offerBetweenSetupDecisions }

func (h offerDuringFailedClaim) ClaimRecovery(func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	// A successful ordinary hook publishes an offer before this failed
	// exchange learns that no credential was granted.
	h.listenerState = wakeCycle{Phase: wakeOffered}.encode()
	return agent.RecoveryGrant{}, nil
}

func TestFailedLookupFallthroughWithNoGrantKeepsANewOffer(t *testing.T) {
	h := offerDuringFailedClaim{&offerBetweenSetupDecisions{fakeHost: &fakeHost{listenerState: New().InitialListenerState()}}}
	event := toolEvent("zalki__list_agents")
	event.NativeEvent = toolFailed
	var out bytes.Buffer
	if err := New().afterToolCall(h, event, "grok:x", &out); err != nil || out.Len() != 0 {
		t.Fatal("failed no-grant lookup emitted unexpected context", err)
	}
	if h.passes != 1 || readCycle(h.listenerState).Phase != wakeOffered {
		t.Fatal("failed lookup re-entered the completed lookup policy and spent a fresh offer")
	}
}
