package grok

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Identity of a chat. The hooks of this client are known only by the chat id, which is public, so the
// key of a chat is not given out at its start. A chat is "unclaimed" until one claim gets its key;
// after that it is "issued", and every later claim is refused and counted.
const (
	unclaimed = "unclaimed"
	issued    = "issued"
	// maxRefused bounds the count so that the stored state stays small; maxReissued bounds the repairs.
	maxRefused, maxReissued = 1000, 1000
)

// chatState is what the adapter keeps for a chat.
type chatState struct {
	Identity string `json:"identity"`
	// Refused counts the claims turned down for this chat since its key was issued.
	Refused int `json:"refused,omitempty"`
	// Reissued counts the keys the chat got again after the first one, each time its user typed the
	// connect command in it.
	Reissued int `json:"reissued,omitempty"`
	// Takeovers counts the repairs that replaced a wake helper that was running. A repair made while no
	// helper runs clears it. It is capped like the other counts.
	Takeovers int `json:"takeovers,omitempty"`
	// PermitUntil (Unix seconds) is the end of the permit that the user's typed command gives: until then
	// one claim of the chat is a repair and gets a fresh key. It is used once.
	PermitUntil int64 `json:"permit_until,omitempty"`
}

var _ agent.SessionStateAdapter = Adapter{}

// DecodeState starts a chat as unclaimed and accepts only its own states.
func (Adapter) DecodeState(input agent.StateInput) (json.RawMessage, error) {
	state, err := readState(input.State)
	if err != nil {
		return nil, err
	}
	return encodeState(state), nil
}

func readState(raw json.RawMessage) (chatState, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return chatState{Identity: unclaimed}, nil
	}
	var state chatState
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return chatState{}, fmt.Errorf("%s chat state: %w", label, err)
	}
	if decoder.More() || !state.valid() {
		return chatState{}, errors.New(label + " chat state is not valid")
	}
	return state, nil
}

// valid says whether the state holds only values that this adapter writes: a known identity, counts in their
// range, and no counts at all for a chat that was never given a key.
func (s chatState) valid() bool {
	if s.Identity != unclaimed && s.Identity != issued {
		return false
	}
	if s.Refused < 0 || s.Refused > maxRefused || s.Reissued < 0 || s.Reissued > maxReissued || s.Takeovers < 0 || s.Takeovers > maxReissued || s.PermitUntil < 0 {
		return false
	}
	return s.Identity != unclaimed || (s.Refused == 0 && s.Reissued == 0 && s.Takeovers == 0 && s.PermitUntil == 0)
}

func encodeState(state chatState) json.RawMessage {
	raw, _ := json.Marshal(state)
	return raw
}

// claimIdentity asks core for the key of this chat. The first claim of a chat gets it, in a grant
// that only the hook handler sees; core stores only its hash. So does a claim made while the user's
// permit is valid (the user typed the connect command): the chat gets a fresh key, the old key is void,
// the count of refused claims starts again. Any other later claim gets no grant: core keeps the key,
// stores the count of refused claims and writes a limited warning to the log. A grant with no
// capability is also what core returns when the chat is retired, has ended, or waits for a
// permission prompt.
func claimIdentity(host agent.LifecycleHost, at time.Time) (agent.RecoveryGrant, error) {
	return host.ClaimRecovery(claimPolicy(at))
}

// claimPolicy decides one claim at the time at.
func claimPolicy(at time.Time) func(model.SessionView) (agent.RecoveryDecision, error) {
	return func(view model.SessionView) (agent.RecoveryDecision, error) {
		state, err := readState(view.AdapterState)
		if err != nil {
			return agent.RecoveryDecision{}, err
		}
		switch {
		case state.Identity == unclaimed:
			return agent.RecoveryDecision{Recover: true, AdapterState: encodeState(chatState{Identity: issued})}, nil
		case state.PermitUntil > at.Unix():
			next := chatState{Identity: issued, Reissued: min(state.Reissued+1, maxReissued)}
			if !view.ListenerRunning {
				return agent.RecoveryDecision{Recover: true, AdapterState: encodeState(next)}, nil
			}
			// The user's typed command while a wake helper runs: the helper is replaced. The weak identity
			// class lets a program that runs as the user do the same, so each takeover is counted and its
			// log line is limited like the refusals.
			next.Takeovers = min(state.Takeovers+1, maxReissued)
			return agent.RecoveryDecision{Recover: true, Takeover: true, Quiet: !warnAt(next.Takeovers), AdapterState: encodeState(next)}, nil
		}
		counted := state.Refused < maxRefused
		if counted {
			state.Refused++
		}
		state.PermitUntil = 0 // A permit that ran out is gone.
		return agent.RecoveryDecision{Refused: true, Quiet: !counted || !warnAt(state.Refused), AdapterState: encodeState(state)}, nil
	}
}

// permitPolicy gives the chat the user's permit for permitTTL from at: the user typed the connect
// command. A chat that is not issued yet needs none (its first claim is free).
func permitPolicy(at time.Time) func(model.SessionView) (agent.LifecycleChange, error) {
	return func(view model.SessionView) (agent.LifecycleChange, error) {
		state, err := readState(view.AdapterState)
		if err != nil || state.Identity != issued {
			return agent.LifecycleChange{}, err
		}
		state.PermitUntil = at.Add(permitTTL).Unix()
		return agent.LifecycleChange{AdapterState: encodeState(state)}, nil
	}
}

// warnAt says whether the refusal with this count is written to the log: the first three and then
// every tenth power, so that a process that claims again and again adds a few lines and no more.
func warnAt(count int) bool {
	switch count {
	case 1, 2, 3, 10, 100, maxRefused:
		return true
	}
	return false
}

// Checks reports the identity problems of this client's chats: a chat whose claim was turned down
// at least once may have lost its key to another process, and cannot send or reply until the user
// types the connect command in it; so is a chat whose running wake helper was replaced by a repair.
func (Adapter) Checks(input agent.DiagnosticInput) []agent.Check {
	problems := 0
	for _, raw := range input.SessionStates {
		if state, err := readState(raw); err == nil && (state.Refused > 0 || state.Takeovers > 0) {
			problems++
		}
	}
	if problems == 0 {
		return nil
	}
	return []agent.Check{{
		Name:   fmt.Sprintf("%s: %d %s identity claimed more than once, so it may not be able to send or reply", label, problems, plural(problems, "chat had its", "chats had their")),
		Status: "note", Fix: "type /zalki-connect in that chat", Reply: true,
	}}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
