package antigravity

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestDescriptorDeclaresWhatAgyProved(t *testing.T) {
	d := New(true).Descriptor()
	if d.Kind != "antigravity" || d.Label != "Antigravity" || d.HookEventKey != "hookEventName" || d.Executable != "agy" || d.OwnerRole != "client" {
		t.Fatalf("descriptor identity = %+v", d)
	}
	if want := []string{"agy"}; !reflect.DeepEqual(d.ProcessNames, want) {
		t.Fatalf("process names = %v, want %v: a shared app process must not own a chat", d.ProcessNames, want)
	}
	// Three hooks only: a tool hook that fails would block the user's tool.
	want := map[string]string{"SessionStart": "SessionStart", "PreInvocation": "Activity", "Stop": "Stop"}
	if !reflect.DeepEqual(d.Hooks, want) {
		t.Fatalf("hooks = %v, want %v", d.Hooks, want)
	}
	if want := []agent.NativeField{{Key: "conversationId", Kind: agent.NativeString, Capture: agent.CaptureID}, {Key: "terminationReason", Kind: agent.NativeString}}; !reflect.DeepEqual(d.Native, want) {
		t.Fatalf("native fields = %+v", d.Native)
	}
	if d.Lifecycle != (agent.Lifecycle{ActivityMayRegister: true, TracksActiveChat: true, KeepsLiveOwner: true}) || d.UncertainReceiver != uncertainReceiverText || d.UncertainAcknowledged != uncertainAcknowledgedText {
		t.Fatalf("lifecycle %+v and wording are not the declared ones", d)
	}
}

func TestCapabilitiesAreHookDeliveryWithoutIdleWake(t *testing.T) {
	want := model.ReceiveCapabilities{Delivery: "next_invocation_or_stop_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, LifecycleHooks: true, HookDelivery: true}
	if got := New(false).ReceiveCapabilities(model.Session{}); got != want {
		t.Fatalf("capabilities with idle wake off = %+v, want %+v", got, want)
	}
	want.RequiresListener = true
	if got := New(true).ReceiveCapabilities(model.Session{}); got != want {
		t.Fatalf("capabilities with idle wake on = %+v, want %+v: a chat may take a listener, and without one it is not woken", got, want)
	}
	if receipt := New(true).Deliver(t.Context(), model.Message{}, model.Session{}); receipt.Status != model.StatusPendingActivity {
		t.Fatalf("receipt status = %q, want %q: there is no live path to a chat", receipt.Status, model.StatusPendingActivity)
	}
	if transport, listener := New(true).Health(nil, model.Session{}); transport != "deferred" || listener != "" {
		t.Fatalf("health = %q, %q", transport, listener)
	}
}

func hookInput(event, native string) agent.HookInput {
	return agent.HookInput{Event: event, Native: json.RawMessage(native)}
}

func TestNormalizeHookTakesTheSessionIDFromTheConversation(t *testing.T) {
	got, err := New(true).NormalizeHook(hookInput("PostToolUse", `{"conversationId":"c-1"}`))
	if err != nil || got.SessionID != "c-1" || got.Event != "PostToolUse" {
		t.Fatalf("normalized = %+v, %v", got, err)
	}
	if got, _ := New(true).NormalizeHook(hookInput("SessionStart", "")); got.SessionID != "" {
		t.Fatalf("a payload without a conversation id got the session id %q", got.SessionID)
	}
}

func TestNormalizeHookTurnsOnlyAnAbnormalStopIntoAnInterrupt(t *testing.T) {
	for reason, want := range map[string]string{
		"NO_TOOL_CALL": "Stop", "": "Stop", "USER_CANCELED": "Interrupt", "ERROR": "Interrupt", "MAX_INVOCATIONS": "Interrupt",
		"MAX_FORCED_INVOCATIONS": "Interrupt", "MAX_TOKEN_BUDGET_EXCEEDED": "Interrupt", "TERMINAL_STEP_TYPE": "Interrupt",
		"TERMINAL_CUSTOM_HOOK": "Interrupt", "INJECTED_RESPONSE": "Interrupt",
	} {
		native := `{"conversationId":"c-1"}`
		if reason != "" {
			native = `{"conversationId":"c-1","terminationReason":"` + reason + `"}`
		}
		got, err := New(true).NormalizeHook(hookInput("Stop", native))
		if err != nil || got.Event != want {
			t.Errorf("Stop with reason %q became %q, want %q (%v)", reason, got.Event, want, err)
		}
	}
	// Only a Stop is looked at.
	if got, _ := New(true).NormalizeHook(hookInput("PostToolUse", `{"terminationReason":"ERROR"}`)); got.Event != "PostToolUse" {
		t.Fatalf("a model call with a reason became %q", got.Event)
	}
}

func TestStateCountsContinuesAndRefusesNonsense(t *testing.T) {
	adapter := New(true)
	empty, err := adapter.DecodeState(agent.StateInput{})
	if err != nil || string(empty) != `{}` {
		t.Fatalf("empty state = %s, %v", empty, err)
	}
	kept, err := adapter.DecodeState(agent.StateInput{State: json.RawMessage(`{"continues":3}`)})
	if err != nil || string(kept) != `{"continues":3}` {
		t.Fatalf("state = %s, %v", kept, err)
	}
	for _, raw := range []string{`{"continues":-1}`, `{"continues":6}`, `{"continues":99}`} {
		if got, err := adapter.DecodeState(agent.StateInput{State: json.RawMessage(raw)}); err != nil || string(got) != `{}` {
			t.Errorf("state %s became %s (%v), want the count reset", raw, got, err)
		}
	}
	if _, err := adapter.DecodeState(agent.StateInput{State: json.RawMessage(`[]`)}); err == nil {
		t.Fatal("a state that is not an object was accepted")
	}
}

// The one line the install command prints for Antigravity.
func TestInstallNoticeIsOneLineThatNamesTheRule(t *testing.T) {
	const base = "Antigravity: restart agy to load the Zalki hooks. To let agy chats use the Zalki tools without asking, allow mcp(zalki/*) in agy's permission rules; Zalki does not change permissions."
	if got := New(false).Descriptor().InstallNotice; got != base {
		t.Fatalf("install notice with idle wake off = %q, want %q", got, base)
	}
	// With idle wake on, the same line also says how idle chats are woken.
	want := base + " " + idleWakeFact
	got := New(true).Descriptor().InstallNotice
	if got != want || strings.Contains(got, "\n") {
		t.Fatalf("install notice = %q, want one line %q", got, want)
	}
}

// A chat whose helper listens can be woken: the capabilities say so, and only
// when idle wake is on.
func TestAChatWithAHelperCanBeWokenOnlyWithIdleWakeOn(t *testing.T) {
	armed := model.Session{Listener: &model.ListenerLease{ID: "l1", Generation: "g1"}}
	on := New(true).ReceiveCapabilities(armed)
	if !on.IdleWake || on.Delivery != "agentapi_wake_helper" || !on.RequiresListener {
		t.Fatalf("with a helper and idle wake on: %+v", on)
	}
	if off := New(false).ReceiveCapabilities(armed); off.IdleWake || off.RequiresListener {
		t.Fatalf("with idle wake off: %+v", off)
	}
	if without := New(true).ReceiveCapabilities(model.Session{}); without.IdleWake {
		t.Fatalf("with no helper: %+v", without)
	}
}
