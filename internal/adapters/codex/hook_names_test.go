package codex

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

// Every hook handler Zalki declares for Codex has the title "Zalki <event>", which
// Codex shows in /hooks; without a status message it shows "Unnamed hook". Codex
// trusts the handler together with this text, so the trust check must still be
// able to hash it.
func TestCodexHookHandlersHaveATitleThatTheTrustCheckCanHash(t *testing.T) {
	declared := Adapter{}.Configuration("/opt/zalki", nil)
	var hooks map[string]any
	for _, file := range declared {
		if file.Path == ".codex/hooks.json" {
			hooks, _ = file.JSON["hooks"].(map[string]any)
		}
	}
	if len(hooks) != 8 {
		t.Fatalf("declared %d events, want the 7 lifecycle events and PreToolUse", len(hooks))
	}
	if _, ok := hooks[agent.PreToolUse]; !ok {
		t.Fatal("the PreToolUse hook is not declared")
	}
	for event, entries := range hooks {
		group := entries.([]any)[0].(map[string]any)
		handler := group["hooks"].([]any)[0].(map[string]any)
		if handler["statusMessage"] != "Zalki "+event {
			t.Errorf("%s: statusMessage = %v", event, handler["statusMessage"])
		}
		if _, err := codexHookHash(event, group["matcher"], handler); err != nil {
			t.Errorf("%s: the trust check cannot hash the handler: %v", event, err)
		}
	}
}
