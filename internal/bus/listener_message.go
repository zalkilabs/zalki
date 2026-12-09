package bus

import (
	"encoding/json"
	"strings"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func (l *Lease) prepareWake(current model.Session, policy agent.ListenerCycleAdapter, id string) error {
	r := boundListenerCycle(l.store, current)
	if r.CycleID == "" || l.cycleID == "" {
		// A confirmed socket can still wake this chat after optional history is lost.
		return nil
	}
	if !r.heldBy(l) {
		return model.NewError(model.CodeConflict, "the wake belongs to a different listener cycle")
	}
	l.wakeID = id
	applyListenerMessage(l.store, current, policy, id, agent.ListenerWakePreparing)
	return nil
}

func prepareListenerStart(s Store, current model.Session, adapter agent.Adapter, connect bool) (json.RawMessage, error) {
	policy, ok := adapter.(agent.ListenerCycleAdapter)
	if !ok {
		return nil, nil
	}
	return policy.PrepareListenerStart(listenerView(s, current), connect)
}

// The caller holds the journal lock. Optional state cannot delay the original
// message transaction, even if the separate file has become unreadable.
func recordListenerResponse(s Store, message model.Message, event agent.ListenerMessageEvent) {
	kind, _, _ := strings.Cut(message.To, ":")
	policy := cyclePolicy(s, kind)
	if policy == nil {
		return
	}
	current, err := s.session(message.To)
	if err != nil || current.Retired || current.Generation != message.TargetGeneration {
		return
	}
	applyListenerMessage(s, current, policy, message.ID, event)
}

func applyListenerMessage(s Store, current model.Session, policy agent.ListenerCycleAdapter, id string, event agent.ListenerMessageEvent) {
	v := viewOf(current)
	v.ListenerState = (hookRuntime{store: s}).ListenerState(current)
	if v.ListenerState == nil {
		return
	}
	advanceListenerMessage(s, current, policy, &v, id, event)
}

func advanceListenerMessage(s Store, current model.Session, policy agent.ListenerCycleAdapter, v *model.SessionView, id string, event agent.ListenerMessageEvent) {
	next, err := policy.ListenerMessage(*v, id, event)
	if err == nil && next != nil {
		err = writeListenerState(s, current, next)
		if err == nil {
			v.ListenerState = next
		}
	}
	leaveDeliveryAvailable(s, current.ID, err)
}

// A still-loaded older server writes the same durable replies and parent
// acknowledgements but knows nothing about listener history. Also, a reply
// can commit before the helper records the ID it printed. Under the journal
// lock, reconcile only an acknowledged parent of this exact wake.
func recoverListenerResponse(s Store, current model.Session, policy agent.ListenerCycleAdapter, v *model.SessionView) {
	id := policy.PendingListenerMessage(v.ListenerState)
	if id == "" {
		return
	}
	parent, err := s.message(id)
	if err != nil || parent.To != current.ID || parent.TargetGeneration != current.Generation || parent.AcknowledgedAt == "" {
		return
	}
	event, err := durableListenerResponse(s, parent)
	if err != nil {
		leaveDeliveryAvailable(s, current.ID, err)
		return
	}
	advanceListenerMessage(s, current, policy, v, id, event)
}

// Record the outcome of the fixed notice under the journal lock. Close can
// safely repeat a confirmed write or discard an unfinished one for this lease.
func (l *Lease) recordCompletedWake(current *model.Session) error {
	if l.wakeID == "" || !l.ownsCycle(*current) {
		return nil
	}
	policy := cyclePolicy(l.store, current.Kind)
	if policy == nil {
		return nil
	}
	message, err := l.store.message(l.wakeID)
	if err != nil || message.To != l.actor || message.TargetGeneration != l.gen {
		return err
	}
	if !l.wakePrinted {
		applyListenerMessage(l.store, *current, policy, message.ID, agent.ListenerWakeAborted)
		return nil
	}
	applyListenerMessage(l.store, *current, policy, message.ID, agent.ListenerWakePrinted)
	if message.AcknowledgedAt == "" {
		return nil
	}
	v := viewOf(*current)
	v.ListenerState = (hookRuntime{store: l.store}).ListenerState(*current)
	if policy.PendingListenerMessage(v.ListenerState) == message.ID {
		recoverListenerResponse(l.store, *current, policy, &v)
	}
	return nil
}
