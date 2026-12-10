// Package grok implements the adapter for the Grok Build terminal client: its hook
// file and MCP entry, the hook events it sends, and the client's own folders.
// Core messaging and journal policy remain in bus.
package grok

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
	"github.com/zalkilabs/zalki/internal/model"
)

// kind is the adapter's technical id (the client's own folder and variable name).
// label is the public name in list_agents, doctor, the installer notice and the
// docs; it is one constant so that a rename touches one place.
const (
	kind      = "grok"
	label     = "Grok Build"
	ownerRole = "client"
)

// Adapter implements the Grok Build client.
type Adapter struct {
	agent.StandardHooks
	configFile, stateDir string
}

var (
	_ agent.HookAdapter          = Adapter{}
	_ agent.ConfigurationAdapter = Adapter{}
	_ agent.ForeignClientAdapter = Adapter{}
	_ agent.CallClaimerAdapter   = Adapter{}
	_ agent.CheckAdapter         = Adapter{}
)

// New returns the Grok Build adapter.
func New() Adapter { return Adapter{} }

// WithPaths selects the config and state paths pinned by this invocation.
func (a Adapter) WithPaths(configFile, stateDir string) Adapter {
	a.configFile, a.stateDir = configFile, stateDir
	return a
}

// Paths relative to the home directory. hooksPath is a file Zalki owns as a whole:
// the client reads every *.json in its hooks folder, so a dedicated file never
// touches another tool's hooks. configPath is the client's own settings file; only
// the Zalki MCP block is added to it.
const (
	hooksPath  = ".grok/hooks/zalki.json"
	configPath = ".grok/config.toml"
	skillPath  = ".grok/skills/zalki-connect/SKILL.md"
	rootEnv    = "GROK_HOME"
)

// Configuration declares the hook file, the MCP entry and the command file. The hook file and the
// command file are files zalki owns as a whole, so uninstall removes them again. The hook file uses
// the matcher-group shape the client documents for its hooks folder. The MCP entry is a TOML block named zalki: by the
// client's rule that its own config outranks the Claude-compatible source, it replaces a
// Claude-sourced entry of the same name instead of adding a second copy.
func (a Adapter) Configuration(binary string, args []string) []model.ConfigDeclaration {
	return declarations(a.Descriptor().Hooks, binary, args)
}

// declarations are the hook file, the MCP entry and the command file.
func declarations(events map[string]string, binary string, args []string) []model.ConfigDeclaration {
	hooks, _ := json.MarshalIndent(clientconfig.HookConfig(events, clientconfig.HookCommand(binary, args, kind), false), "", "  ")
	command, _ := json.Marshal(binary)
	arguments, _ := json.Marshal(append(append([]string{}, args...), "mcp", "--client", kind))
	mcp := fmt.Sprintf("\n[mcp_servers.zalki]\ncommand = %s\nargs = %s\n", command, arguments)
	return []model.ConfigDeclaration{
		{Path: hooksPath, ConfigRootEnv: rootEnv, Draft: "grok-hooks.json", Text: string(hooks) + "\n"},
		{Path: configPath, ConfigRootEnv: rootEnv, Draft: "grok-mcp.toml", TOML: mcp},
		{Path: skillPath, ConfigRootEnv: rootEnv, Draft: "grok-connect-skill.md", Text: connectSkill(binary), OwnedFolder: true},
	}
}

// Descriptor names the client and the hook events the installed file subscribes to.
// The event name arrives under hook_event_name in Claude's PascalCase (the client
// sends it twice, also in snake case under hookEventName; core reads this one).
func (Adapter) Descriptor() agent.AdapterDescriptor {
	return agent.AdapterDescriptor{
		Kind: kind, Label: label, HookEventKey: "hook_event_name", Native: nativeFields,
		Hooks: map[string]string{
			"SessionStart": "SessionStart", "SessionEnd": "SessionEnd", "UserPromptSubmit": "UserPromptSubmit",
			"PostToolUse": "PostToolUse", toolFailed: "PostToolUse", "Stop": "Stop", "StopCancelled": "Interrupt",
		},
		Lifecycle: agent.Lifecycle{StartsOnPrompt: true},
		// No process names: the owner of a chat comes from the client's own list of open chats (see
		// RegisterHook), never from the parent processes of a hook, which run in a shared daemon.
		OwnerRole: ownerRole, Executable: "grok",
		InstallNotice: label + ": the client asks you to trust each new folder once, because Zalki adds a hook.",
		Notes:         []string{"Check GROK_HOME and HOME for the client's folder. Use an absolute UTF-8 path; a leading ~ is not expanded."},
	}
}

// RegisterHook registers a chat at its start. Its owner is the process the client lists for the chat.
// The start of a chat that is already registered changes nothing of it, whoever sends the start and
// whatever its source: the chat keeps its generation, its credential and its state (a start with the
// public chat id must not reset a claim or take a chat over). A chat that ended and starts again is
// registered anew.
func (Adapter) RegisterHook(event agent.HookInput) (agent.HookRegistration, error) {
	return agent.HookRegistration{PreserveGeneration: true, KeepCredential: true, Owner: ownerOf(Adapter{}.ConfigDir(), event.SessionID)}, nil
}

// ForeignClient says what makes a hook call not look like a call of a Grok Build chat that is open:
// "env" when the client's own variables (the chat id and the event name) are missing, "session" when
// the chat id of the input is not the one in the environment, and "not_listed" when a start hook
// comes from a chat that the client does not list as open with a running process. Only a start can
// register a chat, so only a start needs the listing: the end of a chat may come after the client
// has dropped its row. A start waits a short time for the row (see openChatSoon), because the client can
// run its start hook before it lists the chat; a start that core asks about at a prompt does not wait.
func (Adapter) ForeignClient(event agent.HookInput, decoded bool) []string {
	return foreignChecks(event, decoded, !event.StartOnPrompt)
}

// foreignChecks is ForeignClient; wait says whether a start may wait a short time for the client to list
// the chat (see waitForRow). A call that only asks whether another adapter's client sent it never waits.
func foreignChecks(event agent.HookInput, decoded, wait bool) []string {
	id := os.Getenv("GROK_SESSION_ID")
	if id == "" || os.Getenv("GROK_HOOK_EVENT") == "" {
		return []string{"env"}
	}
	if !decoded {
		return nil
	}
	if !strings.EqualFold(id, event.SessionID) {
		return []string{"session"}
	}
	if event.Event == "SessionStart" && !openChatSoon(Adapter{}.ConfigDir(), id, wait) {
		return []string{"not_listed"}
	}
	return nil
}

// ClaimsCall says that a hook call is a call of a chat of this client: the call has the chat id and the
// event name in the environment that the client sets for its own hooks, the id is the one of the input, and
// a start comes from a chat the client lists as open. The client also runs the hook settings of Claude
// Code, so Claude's hook command receives these calls; the claim ends them there. Another program gains
// nothing by claiming: the claim ends a call at the other adapter and registers nothing. The input is read
// as Claude's hook sends it, so the client's own spelling of its keys is not judged.
func (Adapter) ClaimsCall(event agent.HookInput) bool {
	return len(foreignChecks(event, true, false)) == 0
}

// ConfigDir is the client's folder: GROK_HOME when it is an absolute path, else ~/.grok.
func (Adapter) ConfigDir() string {
	home, _ := os.UserHomeDir()
	return clientconfig.ConfigDir(rootEnv, filepath.Join(home, ".grok"))
}

// StartupOutput keeps registration silent. The client presents the idle wake offer at a tool hook.
func (Adapter) StartupOutput(agent.StartupContext) (any, error) {
	return map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": "SessionStart"}}, nil
}
