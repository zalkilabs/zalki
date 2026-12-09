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
const offerGrok = true

// Settings are the invocation-local values that change how an adapter behaves.
type Settings struct {
	// CodexAllowQueueFallback is the codex.allow_queue_fallback setting.
	CodexAllowQueueFallback bool
	// AntigravityIdleWake is the antigravity.idle_wake setting.
	AntigravityIdleWake bool
	// Grok carries this invocation's wake setting and helper paths. Its zero value enables idle wake.
	Grok grok.Adapter
	// ConfigFile is the resolved Zalki settings path used in refusal guidance.
	ConfigFile string
	// ClientVersion is the Zalki build version that Codex receives when its
	// app-server is initialized.
	ClientVersion string
}

// Builtin returns a registry of every compiled-in adapter with the default
// settings. It carries no Codex settings and no client version, so it is for
// listing and configuration; the CLI builds its delivery registry with
// BuiltinWithCodex or BuiltinWith.
func Builtin() *agent.Registry {
	return BuiltinWith(Settings{AntigravityIdleWake: true})
}

// BuiltinWithCodex copies invocation-local queue policy into the Codex adapter.
// Every other setting has its default.
func BuiltinWithCodex(allow bool, configFile, clientVersion string) *agent.Registry {
	return BuiltinWith(Settings{CodexAllowQueueFallback: allow, AntigravityIdleWake: true, ConfigFile: configFile, ClientVersion: clientVersion})
}

// BuiltinWith returns a registry of every compiled-in adapter, with the
// invocation-local settings copied into the adapters that use them. Grok is
// held back while offerGrok is false.
func BuiltinWith(settings Settings) *agent.Registry {
	list := []agent.Adapter{codex.New(settings.CodexAllowQueueFallback, settings.ConfigFile).WithClientVersion(settings.ClientVersion), claude.New(), cursor.New(), antigravity.New(settings.AntigravityIdleWake)}
	if offerGrok {
		list = append(list, settings.Grok)
	}
	r, err := agent.NewRegistry(list...)
	if err != nil {
		panic(err)
	}
	return r
}
