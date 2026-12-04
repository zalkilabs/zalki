package grok

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Identity of a chat. The hooks of this client are known only by the chat id, which is public, so the
// key of a chat is not given out at its start. A chat is "unclaimed" until one claim gets its key;
// after that it is "issued", and every later claim is refused and counted.
const (
	unclaimed = "unclaimed"
	issued    = "issued"
	// maxRefused bounds the count so that the stored state stays small.
	maxRefused = 1000
)

// chatState is what the adapter keeps for a chat.
type chatState struct {
	Identity string `json:"identity"`
	// Refused counts the claims turned down for this chat since its key was issued.
	Refused int `json:"refused,omitempty"`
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
	if decoder.More() || (state.Identity != unclaimed && state.Identity != issued) || state.Refused < 0 || state.Refused > maxRefused || (state.Identity == unclaimed && state.Refused != 0) {
		return chatState{}, errors.New(label + " chat state is not valid")
	}
	return state, nil
}

func encodeState(state chatState) json.RawMessage {
	raw, _ := json.Marshal(state)
	return raw
}

// claimIdentity asks core for the key of this chat. The first claim of a chat gets it, in a grant
// that only the hook handler sees; core stores only its hash. A later claim gets no grant: core keeps
// the key, stores the count of refused claims and writes one warning to the log. A grant with no
// capability is also what core returns when the chat is retired, has ended, or waits for a
// permission prompt.
func claimIdentity(host agent.LifecycleHost) (agent.RecoveryGrant, error) {
	return host.ClaimRecovery(claimPolicy)
}

func claimPolicy(view model.SessionView) (agent.RecoveryDecision, error) {
	state, err := readState(view.AdapterState)
	if err != nil {
		return agent.RecoveryDecision{}, err
	}
	if state.Identity == unclaimed {
		return agent.RecoveryDecision{Recover: true, AdapterState: encodeState(chatState{Identity: issued})}, nil
	}
	counted := state.Refused < maxRefused
	if counted {
		state.Refused++
	}
	return agent.RecoveryDecision{Refused: true, Quiet: !counted || !warnAt(state.Refused), AdapterState: encodeState(state)}, nil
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
// types the connect command in it.
func (Adapter) Checks(input agent.DiagnosticInput) []agent.Check {
	problems := 0
	for _, raw := range input.SessionStates {
		if state, err := readState(raw); err == nil && state.Refused > 0 {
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
