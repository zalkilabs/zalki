package adapters_test

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
)

// Keeping the credential of a chat that starts again is something an adapter must ask for. None of the
// built-in clients does, so a start of any of them behaves as it did before the flag existed: the
// registration is replaced or kept by the old rules alone.
func TestNoBuiltInAdapterAsksToKeepACredential(t *testing.T) {
	registry := adapters.Builtin()
	checked := 0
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
			checked++
			if registration.KeepCredential {
				t.Errorf("%s (source %q) asks to keep the credential of a chat", kind, source)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no registration was checked")
	}
}
