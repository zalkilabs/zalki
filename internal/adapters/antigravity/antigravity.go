// Package antigravity is the adapter for Antigravity (the agy command). Zalki
// installs three hooks: SessionStart, which
// registers the conversation and gives it its credentials, PreInvocation, which
// runs before each model call (it registers a resumed chat that sent no start
// hook, revives a retired one and delivers messages), and Stop, which can
// continue a turn that is about to end. An idle chat is woken by a Zalki helper that
// the chat starts (see agy-listen); without one a message waits for its next hook.
package antigravity

import (
	"context"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Adapter implements the Antigravity client.
type Adapter struct {
	agent.StandardHooks
	wake bool
}

var (
	_ agent.HookAdapter         = Adapter{}
	_ agent.SessionStateAdapter = Adapter{}
	_ agent.HealthAdapter       = Adapter{}
)

// New returns the Antigravity adapter. wake is the antigravity.idle_wake setting:
// when it is on, a chat may start the Zalki listener that wakes it while idle.
func New(wake bool) Adapter { return Adapter{wake: wake} }

// The sentences core shows for an Antigravity delivery that is unconfirmed (it may have
// arrived): to the receiver, and after the receiver ACKed it. Each has one %s for
// the message id.
const (
	uncertainReceiverText     = "Message %s may already be in your Antigravity chat. If you can see it, ACK it; otherwise tell the sender delivery is still unconfirmed. Sending another copy may duplicate it."
	uncertainAcknowledgedText = "The receiver ACKed message %s, but Antigravity did not confirm the earlier delivery attempt."
)

func (a Adapter) Descriptor() agent.AdapterDescriptor {
	d := agent.AdapterDescriptor{
		Kind: "antigravity", Label: "Antigravity", HookEventKey: "hookEventName",
		// PreInvocation fires before every model call, also in a resumed chat that sent
		// no start hook. It is the Activity event, which may register the chat.
		Hooks:        map[string]string{"SessionStart": "SessionStart", "PreInvocation": "Activity", "Stop": "Stop"},
		Lifecycle:    agent.Lifecycle{ActivityMayRegister: true, TracksActiveChat: true, KeepsLiveOwner: true},
		Native:       nativeFields,
		ProcessNames: []string{"agy"}, OwnerRole: "client", Executable: "agy", UncertainReceiver: uncertainReceiverText, UncertainAcknowledged: uncertainAcknowledgedText,
		InstallNotice: "Antigravity: restart agy to load the Zalki hooks. To let agy chats use the Zalki tools without asking, allow mcp(zalki/*) in agy's permission rules; Zalki does not change permissions.",
		Notes: []string{
			"A chat that was resumed with agy --resume sends no start hook. Zalki registers it at its first model call and gives it new credentials if it had none.",
		},
	}
	if !a.wake {
		d.Notes = append([]string{"Antigravity idle wake is off. A message reaches a running chat before its next model call or when its turn ends, and an idle chat gets it at its next hook."}, d.Notes...)
		return d
	}
	d.InstallNotice += " " + idleWakeFact
	d.Notes = append([]string{idleWakeNote, reopenedChatNote, idleWakeFact}, d.Notes...)
	return d
}

// idleWakeFact says how an idle chat is woken, that the interface can change, and
// how to turn it off. Install, doctor and the notes all say it the same way.
const idleWakeFact = "Idle Antigravity chats are woken through Antigravity's internal agentapi command, run by a Zalki helper that the chat starts; this interface is not documented for the CLI and can change. Turn it off with: zalki config set antigravity.idle_wake false."

const idleWakeNote = "Antigravity CLI: with the Zalki helper running, an idle chat that is open on screen is woken when a message arrives; otherwise the message waits for the chat's next model call."

const reopenedChatNote = "A chat that is opened again in a new agy process has no wake helper until the chat starts one: the chat is asked to start it again once for each start of agy. If agy's permission rules or its auto mode allow the command, the helper starts without a question to you."

// CallSource says where Antigravity names the chat of a tool call:
// _meta["antigravity.google/conversation_id"] is the conversationId of its
// hooks. Antigravity has no hook that runs before a tool call and gives the call
// no id, so the chat id alone identifies the chat.
func (Adapter) CallSource() agent.CallSource {
	return agent.CallSource{Direct: true, SessionKey: "antigravity.google/conversation_id", MissingRecordHint: "Restart agy so it loads the zalki hooks, send a message in this chat, then call the tool again"}
}

func (a Adapter) ReceiveCapabilities(v model.Session) model.ReceiveCapabilities {
	c := model.ReceiveCapabilities{
		Delivery: "next_invocation_or_stop_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook,
		LifecycleHooks: true, HookDelivery: true, RequiresListener: a.wake,
	}
	if a.wake && v.Listener != nil {
		c.IdleWake, c.Delivery = true, "agentapi_wake_helper"
	}
	return c
}

// Deliver stores the message for the next hook. A chat whose helper listens gets a
// hint on the helper's socket as well, so that an idle chat is woken.
func (Adapter) Deliver(ctx context.Context, msg model.Message, target model.Session) model.Receipt {
	if target.Listener == nil {
		return model.NewReceipt(model.StatusPendingActivity)
	}
	return wakelisten.Signal(ctx, wakelisten.Hint{MessageID: msg.ID, Generation: target.Generation}, target, "Antigravity helper")
}

// Health reports how messages reach the chat: by hooks, and by the wake helper
// while it runs. With idle wake on, a chat without a running helper is "not armed".
func (a Adapter) Health(host agent.HealthHost, v model.Session) (string, string) {
	if !a.wake || host == nil {
		return "deferred", ""
	}
	if host.Listener(v) == model.ListenerRunning {
		return "agentapi_wake_helper", "running"
	}
	return "deferred", "not_armed"
}

var _ agent.RecoveryHintAdapter = Adapter{}

// RecoveryHint is the doctor's next step for a chat with no running helper. The
// chat is asked to start it once each time Antigravity starts; there is nothing to start by hand.
func (Adapter) RecoveryHint(d model.SessionDiagnostic) string {
	if d.ListenerHealth != "not_armed" {
		return ""
	}
	return "no wake helper runs yet; the chat is asked to start it once each time Antigravity starts (you may be asked to allow it; after a refusal it asks again at the next start). To turn idle wake off: zalki config set antigravity.idle_wake false"
}

// StartupOutput gives the new conversation its Zalki instructions as a system message.
func (Adapter) StartupOutput(startup agent.StartupContext) (any, error) {
	return injectStepsReply(startup.Instructions + " " + permissionNote), nil
}

// NormalizeHook takes the session id from the conversation id (Antigravity sends
// no session_id) and turns a turn that did not end normally into an interrupt.
func (Adapter) NormalizeHook(event agent.HookInput) (agent.HookInput, error) {
	native := nativeOf(event)
	event.SessionID = native.ConversationID
	if event.Event == "Stop" && native.TerminationReason != "" && native.TerminationReason != normalEnd {
		event.Event = "Interrupt"
	}
	return event, nil
}
