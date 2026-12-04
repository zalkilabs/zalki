package grok

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestAChatStartsUnclaimed(t *testing.T) {
	raw, err := Adapter{}.DecodeState(agent.StateInput{})
	if err != nil || string(raw) != `{"identity":"unclaimed"}` {
		t.Fatalf("a new chat is unclaimed: %s %v", raw, err)
	}
}

func TestStateAcceptsOnlyItsOwnStates(t *testing.T) {
	for _, good := range []string{`{"identity":"unclaimed"}`, `{"identity":"issued"}`, `{"identity":"issued","refused":3}`} {
		raw, err := Adapter{}.DecodeState(agent.StateInput{State: json.RawMessage(good)})
		if err != nil || string(raw) != good {
			t.Fatalf("%s: %s %v", good, raw, err)
		}
	}
	for _, bad := range []string{
		`{}`, `{"identity":""}`, `{"identity":"other"}`, `{"identity":"issued","refused":-1}`,
		`{"identity":"issued","refused":1001}`, `{"identity":"unclaimed","refused":1}`, `{"identity":"issued","extra":1}`,
		`{"identity":"issued"} {"identity":"issued"}`, `[]`, `null`, `"issued"`,
	} {
		if _, err := (Adapter{}).DecodeState(agent.StateInput{State: json.RawMessage(bad)}); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
}

var epoch = time.Unix(1_000_000, 0)

func view(state string) model.SessionView {
	return model.SessionView{Actor: "grok:x", Kind: "grok", AdapterState: json.RawMessage(state)}
}

func TestTheFirstClaimGetsTheKeyAndLaterClaimsAreRefusedAndCounted(t *testing.T) {
	first, err := claimPolicy(epoch)(view(`{"identity":"unclaimed"}`))
	if err != nil || !first.Recover || first.Refused || string(first.AdapterState) != `{"identity":"issued"}` {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	second, err := claimPolicy(epoch)(view(string(first.AdapterState)))
	if err != nil || second.Recover || !second.Refused || string(second.AdapterState) != `{"identity":"issued","refused":1}` {
		t.Fatalf("second claim: %+v %v", second, err)
	}
	third, err := claimPolicy(epoch)(view(string(second.AdapterState)))
	if err != nil || third.Recover || !third.Refused || string(third.AdapterState) != `{"identity":"issued","refused":2}` {
		t.Fatalf("third claim: %+v %v", third, err)
	}
	// An empty state is a chat that was never initialized: it is unclaimed, not an error.
	if empty, err := claimPolicy(epoch)(view(``)); err != nil || !empty.Recover {
		t.Fatalf("empty state: %+v %v", empty, err)
	}
}

func TestTheCountOfRefusedClaimsHasABound(t *testing.T) {
	decision, err := claimPolicy(epoch)(view(`{"identity":"issued","refused":1000}`))
	if err != nil || !decision.Refused || !decision.Quiet || string(decision.AdapterState) != `{"identity":"issued","refused":1000}` {
		t.Fatalf("at the bound the state does not change and the refusal is quiet: %+v %v", decision, err)
	}
}

// A process that claims again and again must add only a few lines to the log: the refusals with the
// count 1, 2, 3, 10, 100 and 1000 warn, all others are quiet, and nothing warns after the cap.
func TestOnlySomeRefusedClaimsWarn(t *testing.T) {
	state := `{"identity":"issued"}`
	var warned []int
	for call := 1; call <= 1100; call++ {
		decision, err := claimPolicy(epoch)(view(state))
		if err != nil || !decision.Refused {
			t.Fatalf("call %d: %+v %v", call, decision, err)
		}
		if !decision.Quiet {
			warned = append(warned, call)
		}
		state = string(decision.AdapterState)
	}
	want := []int{1, 2, 3, 10, 100, 1000}
	if len(warned) != len(want) {
		t.Fatalf("warned at %v, want %v", warned, want)
	}
	for i := range want {
		if warned[i] != want[i] {
			t.Fatalf("warned at %v, want %v", warned, want)
		}
	}
}

func TestAClaimOnAnUnreadableStateFailsAndChangesNothing(t *testing.T) {
	decision, err := claimPolicy(epoch)(view(`{"identity":"other"}`))
	if err == nil || decision.Recover || decision.Refused || decision.AdapterState != nil {
		t.Fatalf("an unreadable state was claimed: %+v %v", decision, err)
	}
}

func TestChecksNameChatsWhoseClaimWasRefused(t *testing.T) {
	states := func(values ...string) agent.DiagnosticInput {
		input := agent.DiagnosticInput{}
		for _, value := range values {
			input.SessionStates = append(input.SessionStates, json.RawMessage(value))
		}
		return input
	}
	quiet := []agent.DiagnosticInput{{}, states(`{"identity":"unclaimed"}`, `{"identity":"issued"}`), states(`not json`)}
	for _, none := range quiet {
		if checks := (Adapter{}).Checks(none); len(checks) != 0 {
			t.Fatalf("a chat with no refused claim was reported: %+v", checks)
		}
	}
	one := (Adapter{}).Checks(states(`{"identity":"issued","refused":2}`, `{"identity":"issued"}`))
	if len(one) != 1 || !strings.Contains(one[0].Name, "1 chat had its identity claimed more than once") || one[0].Status != "note" || !one[0].Reply || one[0].Fix != "type /zalki-connect in that chat" {
		t.Fatalf("one chat: %+v", one)
	}
	two := (Adapter{}).Checks(states(`{"identity":"issued","refused":1}`, `{"identity":"issued","refused":9}`))
	if len(two) != 1 || !strings.Contains(two[0].Name, "2 chats had their identity claimed more than once") {
		t.Fatalf("two chats: %+v", two)
	}
}

// fakeHost runs the policies a handler hands to core, on a state of its own, and answers as core does: a
// grant for a recovery, none for a refusal. It keeps the state the policies name.
type fakeHost struct {
	state   json.RawMessage
	pending string
	busy    int
	claims  int
}

func (h *fakeHost) UpdateSession(_ string, state model.SessionState, _ bool) error {
	if state == model.StateBusy {
		h.busy++
	}
	return nil
}

func (h *fakeHost) EmitPending(string) (string, error) {
	text := h.pending
	h.pending = ""
	return text, nil
}

func (*fakeHost) CompletedNativePrompt(string, string) (string, error) { return "", nil }

func (h *fakeHost) ApplyLifecycle(policy func(model.SessionView) (agent.LifecycleChange, error)) error {
	change, err := policy(model.SessionView{Actor: "grok:x", Kind: "grok", AdapterState: h.state})
	if err == nil && change.AdapterState != nil {
		h.state = change.AdapterState
	}
	return err
}

func (h *fakeHost) ClaimRecovery(policy func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	decision, err := policy(model.SessionView{Actor: "grok:x", Kind: "grok", AdapterState: h.state})
	if err != nil {
		return agent.RecoveryGrant{}, err
	}
	if decision.Recover || decision.Refused {
		h.state = decision.AdapterState
	}
	if decision.Recover {
		h.claims++
		return agent.RecoveryGrant{Actor: "grok:x", Capability: "key-" + strings.Repeat("k", 4), Instructions: "credentials and plugin text"}, nil
	}
	return agent.RecoveryGrant{}, nil
}

func TestClaimIdentityGivesTheKeyOnceThroughCore(t *testing.T) {
	host := &fakeHost{state: encodeState(chatState{Identity: unclaimed})}
	first, err := claimIdentity(host, epoch)
	if err != nil || first.Capability == "" {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	for range 3 {
		again, err := claimIdentity(host, epoch)
		if err != nil || again.Capability != "" || again.Instructions != "" {
			t.Fatalf("a repeated claim got something: %+v %v", again, err)
		}
	}
	if string(host.state) != `{"identity":"issued","refused":3}` {
		t.Fatalf("state after one claim and three repeats: %s", host.state)
	}
}
