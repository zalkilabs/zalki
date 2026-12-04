package bus

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

func TestRegistrationRuleFollowsWhatTheAdapterAsksFor(t *testing.T) {
	for name, test := range map[string]struct {
		registration agent.HookRegistration
		want         keepRule
	}{
		"nothing":                     {agent.HookRegistration{}, keepNever},
		"keep the registration":       {agent.HookRegistration{PreserveGeneration: true}, keepAlways},
		"keep it unless it runs":      {agent.HookRegistration{PreserveUnlessLive: true}, keepUnlessLive},
		"keep it and its credential":  {agent.HookRegistration{PreserveGeneration: true, KeepCredential: true}, keepWithCredential},
		"credential without keeping":  {agent.HookRegistration{KeepCredential: true}, keepNever},
		"the stronger keep wins":      {agent.HookRegistration{PreserveGeneration: true, PreserveUnlessLive: true}, keepAlways},
		"the credential keep wins":    {agent.HookRegistration{PreserveGeneration: true, PreserveUnlessLive: true, KeepCredential: true}, keepWithCredential},
		"credential with unless-live": {agent.HookRegistration{PreserveUnlessLive: true, KeepCredential: true}, keepUnlessLive},
	} {
		if got := registrationRule(test.registration); got != test.want {
			t.Errorf("%s: rule %d, want %d", name, got, test.want)
		}
	}
}

// A registration that keeps the credential gives the same credential back, one that only keeps the
// registration (a compaction) gets a fresh one, and a chat that is not registered gets a new one.
func TestAKeptRegistrationKeepsItsCredentialOnlyWhenAsked(t *testing.T) {
	for name, test := range map[string]struct {
		rule     keepRule
		sameHash bool
		sameCWD  bool
	}{"compaction": {keepAlways, false, false}, "keep with credential": {keepWithCredential, true, true}, "replace": {keepNever, false, false}} {
		store := fixtureStore(t)
		first, _ := register(t, store, "cursor")
		before := mustSession(t, store, first.ID)
		session, _, preserved, err := registerSession(store, "cursor", first.NativeID, "/elsewhere", nil, test.rule)
		if err != nil {
			t.Fatal(name, err)
		}
		if same := session.KeyHash == before.KeyHash; same != test.sameHash {
			t.Errorf("%s: credential kept = %v, want %v", name, same, test.sameHash)
		}
		if same := session.CWD == before.CWD; same != test.sameCWD {
			t.Errorf("%s: working directory kept = %v, want %v (it is %q)", name, same, test.sameCWD, session.CWD)
		}
		if kept := session.Generation == before.Generation; kept != (test.rule != keepNever) || preserved != kept {
			t.Errorf("%s: generation kept = %v, preserved = %v", name, kept, preserved)
		}
	}
}
