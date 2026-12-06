package adapters_test

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
)

// Keeping the credential of a chat that starts again is something an adapter must ask for. Only Grok Build
// does (a second start of a chat must not take its key away, because the chat id is public), so a start of
// any other client behaves as it did before the flag existed: the registration is replaced or kept by the
// old rules alone.
func TestOnlyGrokBuildAsksToKeepACredential(t *testing.T) {
	registry := adapters.Builtin()
	checked := map[string]int{}
	asked := map[string]int{}
	for _, kind := range registry.Kinds() {
		adapter, err := registry.Lookup(kind)
		if err != nil {
			t.Fatal(err)
		}
		hooks, ok := adapter.(agent.HookAdapter)
		if !ok {
			continue
		}
		for _, source := range []string{"", "new", "startup", "resume", "load", "compact", "clear"} {
			registration, err := hooks.RegisterHook(agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001", Source: source, Event: "SessionStart", CWD: "/workspace"})
			if err != nil {
				continue
			}
			checked[kind]++
			if registration.KeepCredential {
				asked[kind]++
			}
			if registration.KeepCredential != (kind == "grok") {
				t.Errorf("%s (source %q): asks to keep the credential of a chat = %v", kind, source, registration.KeepCredential)
			}
		}
	}
	if len(checked) == 0 {
		t.Fatal("no registration was checked")
	}
	// The Grok Build half must not pass empty: its registrations were really made, and every one asked.
	if checked["grok"] == 0 {
		t.Fatal("no registration of Grok Build was checked")
	}
	if asked["grok"] != checked["grok"] {
		t.Errorf("Grok Build asked to keep the credential in %d of %d registrations", asked["grok"], checked["grok"])
	}
}
