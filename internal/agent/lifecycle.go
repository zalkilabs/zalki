package agent

import (
	"encoding/json"

	"github.com/zalkilabs/zalki/internal/model"
)

// LifecycleTransition names a shared-state change core performs on behalf of
// an adapter. Which transitions a hook may request depends on its event.
type LifecycleTransition int

const (
	TransitionNone LifecycleTransition = iota
	// TransitionPromptReactivate resumes a conversation when the user is visibly
	// working in it: on an actual prompt, or on an Activity hook of an adapter that
	// declares ActivityMayRegister. It also revives one retired by a previous
	// session end or by a prune after its owner exited.
	TransitionPromptReactivate
	// TransitionReady marks a stopped turn ready without reactivating a retired one.
	TransitionReady
)

// LifecycleChange is an adapter policy result. A nil AdapterState keeps the
// current state.
type LifecycleChange struct {
	Transition   LifecycleTransition
	AdapterState json.RawMessage
	// ListenerState is stored separately from the session and never replaces its identity state.
	ListenerState json.RawMessage
	// OfferListener reserves a fresh cycle before the hook displays a start offer.
	OfferListener bool
	// RepairListener allows a user-typed repair event to rebuild missing local listener history.
	RepairListener bool
	// EndListener fences the outstanding listener of an interrupted turn.
	EndListener bool
}

// RecoveryDecision is an adapter's recovery policy result. AdapterState is
// persisted together with the reissued credential when Recover is set, and
// alone when Refused is set. Refused says the policy turned a claim down
// because the chat's credential was already issued: core keeps the credential,
// stores the state (for a count of refusals), and writes one warning to the log
// unless Quiet is set: a policy sets it for a repeat that must not flood the log.
// A refusal that changes no state writes no record. Recover and Refused are never
// both set.
type RecoveryDecision struct {
	Recover bool
	Refused bool
	Quiet   bool
	// Takeover says the adapter takes the claim to be the user's own repair, so that it goes on although a
	// listener holds the chat's lease: core then replaces the key and revokes that lease. Only an adapter
	// sets it; without it a running listener is never replaced through a claim. Quiet applies to its log line.
	Takeover     bool
	AdapterState json.RawMessage
}

// RecoveryGrant is a successful, single-use recovery claim returned only to the
// trusted hook handler. Its plaintext capability is never persisted.
type RecoveryGrant struct {
	Instructions string `json:"-"`
	Actor        string
	Capability   string `json:"-"`
	StateDir     string
	ConfigFile   string
}

// LifecycleHost is the trusted host for adapters whose hooks own client state.
// It is bound to the hook's session and event. Policies run while core holds
// the journal lock: they must be fast and pure, without IO or Store access.
// Core enforces the bounds it can: copied inputs, validated and size-limited
// outputs, event-scoped transitions, and no write when a policy fails.
type LifecycleHost interface {
	HookHost
	ApplyLifecycle(func(model.SessionView) (LifecycleChange, error)) error
	ClaimRecovery(func(model.SessionView) (RecoveryDecision, error)) (RecoveryGrant, error)
	// OfferListenNonce stores the one-use listen offer of the hook's own chat with the hash of a new start
	// code and returns the code, once. Only the adapter of a client that cannot show a helper's ancestry
	// calls it, for the answer to the user's own typed command. It is refused for a retired chat, a chat
	// with no recorded process and a client that takes no listener.
	OfferListenNonce() (string, error)
}
