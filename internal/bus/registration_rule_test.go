package bus

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A resume or start of a known chat whose earlier process is gone keeps its registration, but
// only while the native profile is the same. With another profile the start is not refused: it
// makes a new registration. The profile check of a compaction (the config root) must not apply to
// this start, whichever hook registers it.
func TestAResumeWithAnotherProfileStartsANewRegistrationAndIsNotRefused(t *testing.T) {
	root := t.TempDir()
	s := profileFixtureStore(t, &root, nil)
	v, _ := register(t, s, "fourth")
	hook := agent.HookInput{SessionID: v.NativeID, CWD: v.CWD}
	same, _, kept, err := registerSession(s, v.Kind, v.NativeID, v.CWD, nil, keepUnlessLive, hook)
	if err != nil || !kept || same.Generation != v.Generation {
		t.Fatalf("a resume with the same profile must keep the registration: kept %v, %v", kept, err)
	}
	root = t.TempDir()
	other, _, kept, err := registerSession(s, v.Kind, v.NativeID, v.CWD, nil, keepUnlessLive, hook)
	if err != nil {
		t.Fatalf("a resume with another profile was refused as a compaction: %v", err)
	}
	if kept || other.Generation == v.Generation || other.NativeConfigDir != root {
		t.Fatalf("a resume with another profile must start a new registration: kept %v, %+v", kept, other)
	}
}

// A compaction (the rule that always keeps the registration) with another profile is refused, also
// when a hook registers it: the check of the config root runs first and does not depend on the
// owner rule that a hook registration adds.
func TestACompactionWithAnotherProfileIsRefusedAlsoWhenAHookRegistersIt(t *testing.T) {
	root := t.TempDir()
	s := profileFixtureStore(t, &root, nil)
	v, _ := register(t, s, "fourth")
	root = t.TempDir()
	hook := agent.HookInput{SessionID: v.NativeID, CWD: v.CWD}
	_, key, _, err := registerSession(s, v.Kind, v.NativeID, v.CWD, nil, keepAlways, hook)
	if model.ErrorCodeOf(err) != model.CodeConflict || key != "" || !strings.Contains(err.Error(), "start a fresh session") {
		t.Fatalf("a compaction with another profile was not refused: key %q, %v", key, err)
	}
}

// checkRegistrationAllowed runs the config root check only when the caller says the registration
// is a compaction of a chat that exists, and runs the owner rule only for a hook's registration.
func TestTheRegistrationCheckRunsTheConfigRootCheckOnlyWhenTheCallerAsks(t *testing.T) {
	s := fixtureStore(t)
	current := model.Session{Kind: "fourth", NativeConfigDir: "/profile/a"}
	next := model.Session{Kind: "fourth", NativeConfigDir: "/profile/b"}
	if err := checkRegistrationAllowed(s, current, next, true, false, false); err != nil {
		t.Fatalf("the config root was checked although the caller did not ask: %v", err)
	}
	if err := checkRegistrationAllowed(s, current, next, true, false, true); err != nil {
		t.Fatalf("a hook registration checked the config root although the caller did not ask: %v", err)
	}
	for _, fromHook := range []bool{false, true} {
		err := checkRegistrationAllowed(s, current, next, true, true, fromHook)
		if model.ErrorCodeOf(err) != model.CodeConflict || !strings.Contains(err.Error(), "native profile changed during compaction") {
			t.Fatalf("fromHook %v: the config root check did not refuse: %v", fromHook, err)
		}
	}
	current.Retired = true
	if err := checkRegistrationAllowed(s, current, next, true, true, false); err != nil {
		t.Fatalf("a retired chat has no config root to keep: %v", err)
	}
}

// A compaction of a chat that Zalki does not know yet (there is no earlier record whose profile
// could change) is not refused for its profile: the config root check needs a chat that exists.
func TestACompactionOfAnUnknownChatIsNotRefusedForItsProfile(t *testing.T) {
	root := t.TempDir()
	s := profileFixtureStore(t, &root, nil)
	session, key, err := s.register("fourth", newID(), "/workspace", nil, true)
	if err != nil || key == "" || session.NativeConfigDir != root {
		t.Fatalf("a compaction of an unknown chat was refused or gave no key: %+v %q %v", session, key, err)
	}
}

// The rule that keeps the registration and its credential for a chat that registers again (a client
// whose chats keep their credential) is checked for the config root like a compaction: another
// profile is refused, also when a hook registers it; a chat that Zalki does not know yet is not.
func TestACredentialKeepingStartIsCheckedForItsConfigRootLikeACompaction(t *testing.T) {
	root := t.TempDir()
	s := profileFixtureStore(t, &root, nil)
	v, _ := register(t, s, "fourth")
	hook := agent.HookInput{SessionID: v.NativeID, CWD: v.CWD}
	root = t.TempDir()
	_, key, _, err := registerSession(s, v.Kind, v.NativeID, v.CWD, nil, keepWithCredential, hook)
	if model.ErrorCodeOf(err) != model.CodeConflict || key != "" || !strings.Contains(err.Error(), "start a fresh session") {
		t.Fatalf("a credential-keeping start with another profile was not refused: key %q, %v", key, err)
	}
	session, key, _, err := registerSession(s, "fourth", newID(), "/workspace", nil, keepWithCredential, agent.HookInput{})
	if err != nil || key == "" || session.NativeConfigDir != root {
		t.Fatalf("a credential-keeping start of an unknown chat was refused or gave no key: %+v %q %v", session, key, err)
	}
}
