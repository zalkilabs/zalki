// Package adapters composes the concrete clients into the registry injected by
// the CLI. Client implementations never import this composition package.
package adapters

import (
	"github.com/zalkilabs/zalki/internal/adapters/antigravity"
	"github.com/zalkilabs/zalki/internal/adapters/claude"
	"github.com/zalkilabs/zalki/internal/adapters/codex"
	"github.com/zalkilabs/zalki/internal/adapters/cursor"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
)

// offerGrok says whether the Grok Build adapter is part of the registry users see. While it is false the
// registry does not hold it at all, so no listing (install, upgrade, uninstall, doctor, completion, the
// hook command) can name it and the client is neither offered nor counted. Its adapter is complete and
// tested through agent.NewRegistry directly.
const offerGrok = false

// Builtin returns a registry of every compiled-in adapter. It carries no Codex
// settings and no client version, so it is for listing and configuration; the
// CLI builds its delivery registry with BuiltinWithCodex.
func Builtin() *agent.Registry {
	return BuiltinWithCodex(false, "", "")
}

// BuiltinWithCodex copies invocation-local queue policy into the Codex adapter.
// configFile is the resolved Zalki settings path used in refusal guidance.
// clientVersion is the Zalki build version that Codex receives when its
// app-server is initialized.
func BuiltinWithCodex(allow bool, configFile, clientVersion string) *agent.Registry {
	list := []agent.Adapter{codex.New(allow, configFile).WithClientVersion(clientVersion), claude.New(), cursor.New(), antigravity.New()}
	if offerGrok {
		list = append(list, grok.New())
	}
	r, err := agent.NewRegistry(list...)
	if err != nil {
		panic(err)
	}
	return r
}
