package bus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var allowedTransitions = map[string][]agent.LifecycleTransition{
	"UserPromptSubmit": {agent.TransitionNone, agent.TransitionPromptReactivate},
	"Stop":             {agent.TransitionNone, agent.TransitionReady},
	"Interrupt":        {agent.TransitionNone, agent.TransitionReady},
	"PostToolUse":      {agent.TransitionNone},
	"Activity":         {agent.TransitionNone, agent.TransitionPromptReactivate},
}

// Recovery reissues credentials, so only hooks that observed activity may claim it.
var recoveryEvents = map[string]bool{"PostToolUse": true, "Activity": true, "Stop": true}

func viewOf(v model.Session) model.SessionView {
	return model.SessionView{Actor: v.ID, Kind: v.Kind, Generation: v.Generation, State: v.State, Retired: v.Retired,
		AdapterState: append(json.RawMessage(nil), v.AdapterState...)}
}

func transitionAllowed(event string, transition agent.LifecycleTransition) bool {
	for _, allowed := range allowedTransitions[event] {
		if allowed == transition {
			return true
		}
	}
	return false
}

// applyAdapterState validates a policy's next state before it replaces the
// session's. The adapter's codec must accept it as a current-schema record,
// and whatever the codec returns is bounded and detached again before use.
func (s Store) applyAdapterState(v *model.Session, next json.RawMessage) error {
	if next == nil {
		return nil
	}
	candidate, err := boundedAdapterState(next)
	if err != nil {
		return err
	}
	final, err := s.decodeAdapterState(v.Kind, agent.StateInput{State: candidate})
	if err != nil {
		return err
	}
	v.AdapterState = final
	return nil
}

// lifecycleSession loads the hook's session for a transaction. An unknown
// session is not an error: startup must supply the initial identity.
func (s Store) lifecycleSession(actor, kind string) (model.Session, bool, error) {
	v, err := s.session(actor)
	if errors.Is(err, os.ErrNotExist) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if v.Kind != kind {
		return v, false, model.NewError(model.CodeInvalidIdentity, "lifecycle hook does not match the session's agent")
	}
	return v, true, nil
}

// keepRetiredWhenReplaced stops a prompt from bringing a replaced chat back,
// whatever its client does.
func keepRetiredWhenReplaced(s Store, id string, change agent.LifecycleChange) agent.LifecycleChange {
	if _, replaced, err := replacementOf(s, id); (replaced || err != nil) && change.Transition == agent.TransitionPromptReactivate {
		change.Transition = agent.TransitionNone
	}
	return change
}

func (h hookRuntime) ApplyLifecycle(policy func(model.SessionView) (agent.LifecycleChange, error)) error {
	return h.store.locked(func() error {
		v, ok, err := lifecycleSessionForHook(h)
		if !ok || err != nil {
			return err
		}
		snapshot := listenerView(h.store, v)
		change, err := policy(snapshot)
		if err != nil {
			return err
		}
		if !transitionAllowed(h.event, change.Transition) {
			return model.NewError(model.CodeInvalidTransition, "lifecycle transition is not allowed for this hook event")
		}
		change = keepRetiredWhenReplaced(h.store, v.ID, change)
		if change.Transition == agent.TransitionNone && change.AdapterState == nil && !change.EndListener {
			return h.changeListenerState(v, snapshot.ListenerState, change)
		}
		if err := endInterruptedListener(h, &v, change.EndListener); err != nil {
			return err
		}
		applyLifecycleTransition(&v, change.Transition)
		if err := h.store.applyAdapterState(&v, change.AdapterState); err != nil {
			return err
		}
		if err := saveSessionFor(h.store, v, lifecycleCause(h.event)); err != nil {
			return err
		}
		err = h.changeListenerState(v, snapshot.ListenerState, change)
		if change.EndListener {
			return err
		}
		leaveDeliveryAvailable(h.store, v.ID, err)
		return nil
	})
}

func endInterruptedListener(h hookRuntime, v *model.Session, end bool) error {
	if !end {
		return nil
	}
	if h.event != "Interrupt" {
		return model.NewError(model.CodeInvalidTransition, "only an interrupted turn can end its listener")
	}
	if err := os.Remove(listenOfferPath(h.store.dir, v.ID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	releaseListenerLease(v)
	return nil
}

func applyLifecycleTransition(v *model.Session, transition agent.LifecycleTransition) {
	switch transition {
	case agent.TransitionPromptReactivate:
		v.State, v.UpdatedAt, v.Retired, v.RetiredReason = model.StateBusy, model.Timestamp(), false, ""
	case agent.TransitionReady:
		if !v.Retired {
			v.State, v.UpdatedAt = model.StateReady, model.Timestamp()
		}
	case agent.TransitionNone:
	}
}

// storeRefusal keeps the credential of a refused claim and stores the state the policy names. A
// refusal that changes no state writes no record.
func (h hookRuntime) storeRefusal(v *model.Session, decision agent.RecoveryDecision) error {
	before := v.AdapterState
	if err := h.store.applyAdapterState(v, decision.AdapterState); err != nil {
		return err
	}
	if bytes.Equal(before, v.AdapterState) {
		return nil
	}
	return saveSessionFor(h.store, *v, model.CauseRecovery)
}

// reissueKey gives the session the state the policy names and a new credential, in one save, and
// returns the new key. Only the hash is stored: this reissues the session's own capability rather
// than recovering plaintext from terminal logs or another session. Every credential rotation retires
// the lease: a listener armed under the old capability must not keep receiving for the new one. A
// client that names its tool calls gets no credential (the key is empty), and its lease is retired too.
func (h hookRuntime) reissueKey(v *model.Session, decision agent.RecoveryDecision) (string, error) {
	if err := h.store.applyAdapterState(v, decision.AdapterState); err != nil {
		return "", err
	}
	var next string
	if !h.namesCalls() {
		next = newID() + newID()
		hash := sha256.Sum256([]byte(next))
		v.KeyHash = hex.EncodeToString(hash[:])
	}
	releaseListenerLease(v)
	if err := saveSessionFor(h.store, *v, model.CauseRecovery); err != nil {
		return "", err
	}
	return next, nil
}

// namesCalls says whether the client of this hook names its tool calls, so that
// its chats are never given a capability.
func (h hookRuntime) namesCalls() bool {
	adapter, err := h.store.registry.Lookup(h.kind)
	if err != nil {
		return false
	}
	_, named := adapter.(agent.CallSourceAdapter)
	return named
}

// ClaimRecovery reissues the session's own capability when the adapter policy
// asks for it. Core first excludes retired, exited and approval-pending
// sessions. A session with a running listener is left alone, unless the policy
// marks its decision as a recovery that takes over: then the listener's lease is
// revoked and the key is replaced (a client that names its calls has no key).
// The new credential, the policy's next state and the removal of the old
// listener lease are persisted in one save. Actor,
// generation and pending messages are kept.
func (h hookRuntime) ClaimRecovery(policy func(model.SessionView) (agent.RecoveryDecision, error)) (agent.RecoveryGrant, error) {
	if !recoveryEvents[h.event] {
		return agent.RecoveryGrant{}, model.NewError(model.CodeInvalidTransition, "recovery is not allowed for this hook event")
	}
	var outcome claimOutcome
	err := WithJournalWrite(h.store, func(view JournalView) error {
		var err error
		outcome, err = h.claim(view, policy)
		return err
	})
	if outcome.warn && err == nil {
		h.store.logEvent(slog.LevelWarn, "identity.claim_repeated", eventData{Actor: h.actor})
	}
	if err != nil || !outcome.claimed {
		return agent.RecoveryGrant{}, err
	}
	if outcome.warnTakeover {
		h.store.logEvent(slog.LevelWarn, "identity.listener_taken_over", eventData{Actor: h.actor})
	}
	h.store.logEvent(slog.LevelInfo, "listener.recovery_requested", eventData{Actor: h.actor})
	return agent.RecoveryGrant{Instructions: outcome.instructions, Actor: h.actor, Capability: outcome.key, StateDir: h.store.dir, ConfigFile: h.store.configFile}, nil
}

// claimOutcome is what one claim leaves for ClaimRecovery to report once the journal lock is released.
type claimOutcome struct {
	// claimed says the policy recovered the session. key is empty when the client names its tool calls:
	// its chat is told its actor and gets no capability.
	claimed           bool
	key, instructions string
	// warn says a refused claim is to be written to the log.
	warn bool
	// takeover says a running listener was replaced; warnTakeover says that is to be written to the log.
	takeover, warnTakeover bool
}

// claimable says whether a chat may be claimed now: it is not retired, its process has not ended and it is
// not waiting for an approval.
func (h hookRuntime) claimable(v model.Session) bool {
	return !v.Retired && h.store.sessionLiveness(v) != model.LivenessExited && v.State != model.StateApproval
}

// claim runs the policy for the session of the hook, under the journal lock, and carries out its decision.
func (h hookRuntime) claim(view JournalView, policy func(model.SessionView) (agent.RecoveryDecision, error)) (claimOutcome, error) {
	v, ok, err := lifecycleSessionForHook(h)
	if !ok || err != nil {
		return claimOutcome{}, err
	}
	if !h.claimable(v) {
		return claimOutcome{}, nil
	}
	running := listeners(h.store).listenerStatus(v) == model.ListenerRunning
	snapshot := viewOf(v)
	snapshot.ListenerRunning = running
	decision, err := policy(snapshot)
	if err != nil {
		return claimOutcome{}, err
	}
	// A running listener is replaced only by a claim that the adapter marks as a takeover; every other
	// claim leaves the chat as it is, as before.
	if running && (!decision.Recover || !decision.Takeover) {
		return claimOutcome{}, nil
	}
	switch {
	case decision.Recover && decision.Refused:
		return claimOutcome{}, errors.New("a recovery policy cannot both recover and refuse")
	case decision.Refused:
		return claimOutcome{warn: !decision.Quiet}, h.storeRefusal(&v, decision)
	case !decision.Recover:
		return claimOutcome{}, nil
	}
	next, err := h.reissueKey(&v, decision)
	if err != nil {
		return claimOutcome{}, err
	}
	instructions := startupInstructions(h.actor, next) + "\n" + currentPluginStartup(view, h.store, v, h.pluginStartup, false, nil)
	return claimOutcome{claimed: true, key: next, instructions: instructions, takeover: running, warnTakeover: running && !decision.Quiet}, nil
}
