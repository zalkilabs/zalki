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
	state         json.RawMessage
	listenerState json.RawMessage
	pending       string
	busy          int
	claims        int
	nonce         string
	nonceErr      error
	offers        int
}

func (h *fakeHost) OfferListenNonce() (string, error) {
	h.offers++
	return h.nonce, h.nonceErr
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
	change, err := policy(model.SessionView{Actor: "grok:x", Kind: "grok", AdapterState: h.state, ListenerState: h.listenerState})
	if err == nil && change.ListenerState != nil {
		h.listenerState = change.ListenerState
	}
	if err == nil && change.AdapterState != nil {
		h.state = change.AdapterState
	}
	return err
}

func (h *fakeHost) ClaimRecovery(policy func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	decision, err := policy(model.SessionView{Actor: "grok:x", Kind: "grok", AdapterState: h.state, ListenerState: h.listenerState})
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

func runningView(state string) model.SessionView {
	v := view(state)
	v.ListenerRunning = true
	return v
}

// The user's permit while a wake helper runs is a takeover: counted, and its log line limited like the
// refusals (counts 1, 2, 3, 10, 100 and the cap only).
func TestARepairWhileAHelperRunsIsATakeoverThatIsCountedAndLimited(t *testing.T) {
	first, err := claimPolicy(epoch)(runningView(`{"identity":"issued","permit_until":1000300}`))
	if err != nil || !first.Recover || !first.Takeover || first.Quiet || string(first.AdapterState) != `{"identity":"issued","reissued":1,"takeovers":1}` {
		t.Fatalf("takeover: %+v %v", first, err)
	}
	state, quiet := first.AdapterState, 0
	for n := 2; n <= 12; n++ {
		var next chatState
		_ = json.Unmarshal(state, &next)
		next.PermitUntil = 1000300
		state = encodeState(next)
		again, err := claimPolicy(epoch)(runningView(string(state)))
		if err != nil || !again.Takeover {
			t.Fatalf("takeover %d: %+v %v", n, again, err)
		}
		if again.Quiet {
			quiet++
		}
		state = again.AdapterState
	}
	if quiet != 8 { // counts 4-9, 11 and 12 are quiet; 2, 3 and 10 warn
		t.Fatalf("%d quiet takeovers of 11 more, want 8", quiet)
	}
}

func TestTheTakeoverCountHasABound(t *testing.T) {
	capped := chatState{Identity: issued, Takeovers: maxReissued, PermitUntil: 1000300}
	if again, _ := claimPolicy(epoch)(runningView(string(encodeState(capped)))); !strings.Contains(string(again.AdapterState), `"takeovers":1000`) {
		t.Fatalf("the count has no bound: %s", again.AdapterState)
	}
}

// With no helper the same permit is a plain repair: no takeover, the count is cleared. A keyless chat's first
// claim and a refusal are never takeovers, whatever the listener does.
func TestARepairWithNoHelperAndAFirstClaimAreNeverTakeovers(t *testing.T) {
	plain, err := claimPolicy(epoch)(view(`{"identity":"issued","reissued":4,"takeovers":3,"permit_until":1000300}`))
	if err != nil || !plain.Recover || plain.Takeover || string(plain.AdapterState) != `{"identity":"issued","reissued":5}` {
		t.Fatalf("repair with no helper: %+v %v", plain, err)
	}
	for _, state := range []string{`{"identity":"unclaimed"}`, `{"identity":"issued"}`} {
		decision, err := claimPolicy(epoch)(runningView(state))
		if err != nil || decision.Takeover {
			t.Fatalf("%s: %+v %v", state, decision, err)
		}
	}
}

func TestTheStateOfATakeoverCountHasBounds(t *testing.T) {
	for _, good := range []string{`{"identity":"issued","takeovers":1000}`, `{"identity":"issued","reissued":2,"takeovers":2}`} {
		if _, err := (Adapter{}).DecodeState(agent.StateInput{State: json.RawMessage(good)}); err != nil {
			t.Fatalf("%s: %v", good, err)
		}
	}
	for _, bad := range []string{`{"identity":"issued","takeovers":-1}`, `{"identity":"issued","takeovers":1001}`, `{"identity":"unclaimed","takeovers":1}`} {
		if _, err := (Adapter{}).DecodeState(agent.StateInput{State: json.RawMessage(bad)}); err == nil {
			t.Fatalf("%s was accepted", bad)
		}
	}
	// A chat whose helper was replaced is in the same doctor line as one with refused claims.
	checks := (Adapter{}).Checks(agent.DiagnosticInput{SessionStates: []json.RawMessage{json.RawMessage(`{"identity":"issued","takeovers":1}`), json.RawMessage(`{"identity":"issued","refused":2}`), json.RawMessage(`{"identity":"issued","reissued":3}`)}})
	if len(checks) != 1 || !strings.Contains(checks[0].Name, "2 chats had their identity claimed more than once") {
		t.Fatalf("checks: %+v", checks)
	}
}
