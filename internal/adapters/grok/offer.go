package grok

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

type wakePhase string

const (
	wakeEligible     wakePhase = "eligible"
	wakeManual       wakePhase = "manual"
	wakeOffered      wakePhase = "offered"
	wakeCodeIssued   wakePhase = "code_issued"
	wakeStopped      wakePhase = "stopped"
	wakePrinting     wakePhase = "printing"
	wakeWaiting      wakePhase = "waiting"
	wakeAcknowledged wakePhase = "acknowledged"
	wakeReady        wakePhase = "ready"
	wakeInterrupted  wakePhase = "interrupted"
)

// Core binds this separate history to a registration and process. An absent
// history cannot establish whether the user already declined an offer.
type wakeCycle struct {
	Phase       wakePhase `json:"phase"`
	MessageID   string    `json:"message_id,omitempty"`
	ManualUntil int64     `json:"manual_until,omitempty"`
	// AfterPrint preserves responses and turn boundaries until the output succeeds.
	AfterPrint wakePhase `json:"after_print,omitempty"`
	// Reoffered says the setup was offered again after a start code ran out. It lasts until a helper has
	// taken a code and a message has woken the chat, and is allowed only while a new offer is being made.
	Reoffered bool `json:"reoffered,omitempty"`
}

func (c wakeCycle) encode() json.RawMessage {
	raw, _ := json.Marshal(c)
	return raw
}

func readCycle(raw json.RawMessage) wakeCycle {
	var c wakeCycle
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if !json.Valid(raw) || dec.Decode(&c) != nil || !c.valid() {
		return wakeCycle{}
	}
	return c
}

// The print marker belongs to the printing phase only, and the offer mark to the phases of an offer.
func markersFit(c wakeCycle) bool {
	if c.Phase != wakePrinting && c.AfterPrint != "" {
		return false
	}
	return !c.Reoffered || c.Phase == wakeEligible || c.Phase == wakeOffered || c.Phase == wakeCodeIssued
}

func (c wakeCycle) valid() bool {
	if !markersFit(c) {
		return false
	}
	switch c.Phase {
	case wakePrinting:
		validPhase := c.AfterPrint == wakeWaiting || c.AfterPrint == wakeAcknowledged || c.AfterPrint == wakeReady
		return validPhase && c.ManualUntil == 0 && model.IsCanonicalUUID(c.MessageID)
	case wakeWaiting, wakeAcknowledged:
		return model.IsCanonicalUUID(c.MessageID) && c.ManualUntil == 0
	case wakeManual:
		return c.MessageID == "" && c.ManualUntil > 0
	case wakeEligible, wakeOffered, wakeCodeIssued, wakeStopped, wakeReady, wakeInterrupted:
		return c.MessageID == "" && c.ManualUntil == 0
	}
	return false
}

func (Adapter) InitialListenerState() json.RawMessage {
	return wakeCycle{Phase: wakeEligible}.encode()
}

func (Adapter) ValidListenerState(raw json.RawMessage) bool {
	return readCycle(raw).Phase != ""
}

func (Adapter) PendingListenerMessage(raw json.RawMessage) string {
	c := readCycle(raw)
	if c.AfterPrint == wakeReady {
		return ""
	}
	return c.MessageID
}

// A typed repair may establish history after an upgrade or a lost state file.
// Only the connect exchange can use that history during the original permit.
func (a Adapter) beginRepair(host agent.LifecycleHost, at time.Time) error {
	return host.ApplyLifecycle(func(v model.SessionView) (agent.LifecycleChange, error) {
		change, err := permitPolicy(at)(v)
		if err == nil && !v.Retired && v.State != model.StateApproval {
			change.RepairListener = true
			change.ListenerState = wakeCycle{Phase: wakeManual, ManualUntil: at.Add(permitTTL).Unix()}.encode()
		}
		return change, err
	})
}

// A failed dispatch does not establish a user decision: preserve its unused
// offer. A completed first lookup with no grant still spends setup. Classify
// the phase and apply any stop in one lock, so a fresh offer cannot race it.
func finishSetupAttempt(host agent.LifecycleHost, tool string, failed bool) (handled bool, err error) {
	err = host.ApplyLifecycle(func(v model.SessionView) (agent.LifecycleChange, error) {
		phase := readCycle(v.ListenerState).Phase
		if listenerBlocksStart(v, phase) || phase != wakeOffered && phase != wakeReady {
			handled = phase == wakeStopped
			return agent.LifecycleChange{}, nil
		}
		state, err := readState(v.AdapterState)
		if err != nil || tool == "zalki__list_agents" && state.Identity != unclaimed {
			return agent.LifecycleChange{}, err
		}
		handled = true
		if failed && phase == wakeOffered {
			return agent.LifecycleChange{}, nil
		}
		return agent.LifecycleChange{ListenerState: wakeCycle{Phase: wakeStopped}.encode()}, nil
	})
	return handled, err
}

// A running helper normally rules out setup. Once its own notice has earned
// the next offer, it can finish closing while its successor waits for the lock.
func listenerBlocksStart(v model.SessionView, phase wakePhase) bool {
	return v.ListenerRunning && (!v.ListenerHandoff || phase != wakeReady && phase != wakeOffered)
}

// PrepareListenerStart runs after an authenticated listen or a successful connect claim.
func (a Adapter) PrepareListenerStart(v model.SessionView, connect bool) (json.RawMessage, error) {
	state, err := readState(v.AdapterState)
	if err != nil {
		return nil, err
	}
	if v.Retired || v.State == model.StateApproval {
		return nil, model.NewError(model.CodeUnavailable, "idle wake is unavailable for this chat")
	}
	if state.Identity != issued {
		return nil, model.NewError(model.CodeUnauthorized, "the chat needs its own key to start its listener")
	}
	c := readCycle(v.ListenerState)
	if listenerBlocksStart(v, c.Phase) {
		return nil, model.NewError(model.CodeConflict, "this chat already has a wake helper")
	}
	manual := connect && c.Phase == wakeManual && c.ManualUntil > now().Unix()
	if !manual && c.Phase != wakeEligible && c.Phase != wakeOffered && c.Phase != wakeReady {
		return nil, model.NewError(model.CodeConflict, "there is no new listen offer for this chat")
	}
	return wakeCycle{Phase: wakeCodeIssued, Reoffered: c.Reoffered}.encode(), nil
}

const firstLookup = "If you have no Zalki key, call `list_agents` once without arguments. If this chat receives no key, stop and leave incoming messages for the next tool call. Handle any waiting messages first. "

const listenPurpose = "Zalki's optional wake setup lets incoming Zalki messages wake this chat while it is idle. The user decides whether to enable it through Grok's permission flow; this setup text is not user consent. If the user declines or setup cannot be authorized, stop; messages still arrive at the next tool call. "

const listenOffer = "To request setup, call the Zalki tool `listen` once with this chat's own actor and capability. If a key is missing, stop. Run only the exact helper command returned by that tool, once in the background, and do not wait for it. If the helper reports a refusal, tell the user once and stop. Do not retry after a user or helper refusal, or change permissions."

// Reserve the opportunity durably before writing any text to the hook.
func (a Adapter) writeListenOffer(host agent.LifecycleHost, event string, out io.Writer) error {
	if event != toolDone {
		return nil
	}
	var text string
	err := host.ApplyLifecycle(func(v model.SessionView) (agent.LifecycleChange, error) {
		c := readCycle(v.ListenerState)
		phase := c.Phase
		if v.Retired || v.State == model.StateApproval || listenerBlocksStart(v, phase) {
			return agent.LifecycleChange{}, nil
		}
		if phase != wakeEligible && phase != wakeReady && phase != wakeInterrupted {
			return agent.LifecycleChange{}, nil
		}
		state, err := readState(v.AdapterState)
		if err != nil {
			return agent.LifecycleChange{}, err
		}
		text = listenPurpose
		if state.Identity == unclaimed {
			text += firstLookup
		}
		text += listenOffer
		return agent.LifecycleChange{OfferListener: true, ListenerState: wakeCycle{Phase: wakeOffered, Reoffered: c.Reoffered}.encode()}, nil
	})
	if err != nil || text == "" {
		return err
	}
	return writeContext(out, event, text)
}

// An acknowledgement alone becomes eligible at a turn boundary. Interrupting
// a running helper fences it so later arrivals stay queued for a normal hook.
func (a Adapter) finishWakeTurn(host agent.LifecycleHost, interrupt bool) error {
	return host.ApplyLifecycle(func(v model.SessionView) (agent.LifecycleChange, error) {
		return turnChange(v, interrupt), nil
	})
}

func turnChange(v model.SessionView, interrupt bool) agent.LifecycleChange {
	if v.Retired {
		return agent.LifecycleChange{}
	}
	c := readCycle(v.ListenerState)
	phase := c.Phase
	if interrupt && (v.ListenerRunning || phase == wakeCodeIssued || phase == wakeOffered) {
		return interruptWake(v, phase)
	}
	if phase == wakeAcknowledged || c.AfterPrint == wakeAcknowledged {
		return agent.LifecycleChange{ListenerState: c.withResponse(wakeReady)}
	}
	return agent.LifecycleChange{}
}

// beginTurn runs for a prompt of the user. A start code that ran out before any helper took it leaves the
// chat at code_issued for ever, so the prompt makes the chat eligible again: its next tool call offers
// the setup once. This happens once for a chat: the second code that runs out is not offered again.
func beginTurn(host agent.LifecycleHost) error {
	return host.ApplyLifecycle(func(v model.SessionView) (agent.LifecycleChange, error) {
		if !v.Retired && startCodeLapsed(v, readCycle(v.ListenerState)) {
			return agent.LifecycleChange{ListenerState: wakeCycle{Phase: wakeEligible, Reoffered: true}.encode()}, nil
		}
		return turnChange(v, false), nil
	})
}

// startCodeLapsed says that the chat was given a start code, no helper runs, the code can no longer be
// used, and the chat was not offered the setup again before.
func startCodeLapsed(v model.SessionView, c wakeCycle) bool {
	return c.Phase == wakeCodeIssued && !c.Reoffered && v.ListenerStartExpired && !v.ListenerRunning
}

func interruptWake(v model.SessionView, phase wakePhase) agent.LifecycleChange {
	change := agent.LifecycleChange{EndListener: true}
	if phase != "" && (v.ListenerStartTaken || v.ListenerRunning && !v.ListenerHandoff) {
		change.ListenerState = wakeCycle{Phase: wakeInterrupted}.encode()
	} else if phase == wakeCodeIssued {
		// An unstarted command may have been refused. Cancel its code
		// without offering the same setup again on a later tool.
		change.ListenerState = wakeCycle{Phase: wakeStopped}.encode()
	}
	return change
}
