package main

import (
	"fmt"
	"strings"

	"github.com/zalkilabs/zalki/internal/agent"
)

// refuseIdentifiedChat refuses a command that needs the capability of a chat
// whose client identifies its tool calls: such a chat has no capability, and
// the step says what to do instead.
func refuseIdentifiedChat(registry *agent.Registry, actor, step string) error {
	kind, _, _ := strings.Cut(actor, ":")
	identified := false
	if adapter, err := registry.Lookup(kind); err == nil {
		_, identified = adapter.(agent.CallSourceAdapter)
	}
	if !identified {
		return nil
	}
	return fmt.Errorf("this chat is identified by its client and has no capability: %s; this command is for clients that give a capability", step)
}
