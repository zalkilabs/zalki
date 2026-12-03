package grok

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/agent/agenttest"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestAdapterConformance(t *testing.T) { agenttest.RunWithoutStartupText(t, Adapter{}) }

func TestDescriptorNamesTheClientOnce(t *testing.T) {
	d := Adapter{}.Descriptor()
	if d.Kind != "grok" || d.Label != "Grok Build" || !strings.Contains(d.InstallNotice, "Grok Build") {
		t.Fatalf("the kind and the public label come from one place each: %+v", d)
	}
	want := map[string]string{"SessionStart": "SessionStart", "SessionEnd": "SessionEnd", "UserPromptSubmit": "UserPromptSubmit",
		"PostToolUse": "PostToolUse", "Stop": "Stop", "StopCancelled": "Interrupt"}
	if d.HookEventKey != "hook_event_name" || len(d.Hooks) != len(want) {
		t.Fatalf("hook events: %+v", d.Hooks)
	}
	for native, common := range want {
		if d.Hooks[native] != common {
			t.Fatalf("%s maps to %q, want %q", native, d.Hooks[native], common)
		}
	}
}

func declaredFiles(t *testing.T) []model.ConfigDeclaration {
	t.Helper()
	files := declarations(Adapter{}.Descriptor().Hooks, "/opt/zalki bin/zalki", []string{"--state", "/s"})
	if len(files) != 2 || files[0].Path != ".grok/hooks/zalki.json" || files[1].Path != ".grok/config.toml" {
		t.Fatalf("declared files: %+v", files)
	}
	return files
}

func TestConfigurationFilesFollowGrokHome(t *testing.T) {
	for _, file := range declaredFiles(t) {
		if file.ConfigRootEnv != "GROK_HOME" {
			t.Fatalf("%s does not follow GROK_HOME", file.Path)
		}
	}
}

func TestHookFileHasOneMatcherGroupPerEvent(t *testing.T) {
	file := declaredFiles(t)[0]
	raw, _ := json.Marshal(file.JSON)
	var hooks struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type, Command string
				Timeout       float64
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &hooks); err != nil || len(hooks.Hooks) != 6 {
		t.Fatalf("hook file shape: %s %v", raw, err)
	}
	for event, groups := range hooks.Hooks {
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("%s: %s", event, raw)
		}
		handler := groups[0].Hooks[0]
		if handler.Type != "command" || handler.Timeout != 5 || handler.Command != "'/opt/zalki bin/zalki' '--state' '/s' 'hook' '--agent' 'grok'" {
			t.Fatalf("%s: %s", event, raw)
		}
	}
	if file.OwnedEntry != "" {
		t.Fatalf("the hook file is merged by the built-in rules, not as one owned entry: %q", file.OwnedEntry)
	}
}

func TestMCPEntryIsOneTOMLBlockNamedZalki(t *testing.T) {
	file := declaredFiles(t)[1]
	if file.JSON != nil || file.TOML != "\n[mcp_servers.zalki]\ncommand = \"/opt/zalki bin/zalki\"\nargs = [\"--state\",\"/s\",\"mcp\"]\n" {
		t.Fatalf("mcp block: %q", file.TOML)
	}
}

func TestStartupOutputIsOneFixedLineAndNeverCarriesTheStartupText(t *testing.T) {
	const secret = "04ee134f-5ce9-4c6a-bcd1-3e25c04d3303f7c1b2ab-45f5-4d02-9884-09ac61ce80f4"
	out, err := Adapter{}.StartupOutput(agent.StartupContext{Actor: "grok:x", Capability: secret, Instructions: "Zalki actor: grok:x; your private capability is " + secret})
	raw, _ := json.Marshal(out)
	if err != nil || string(raw) != `{"systemMessage":"Zalki is connected to this Grok Build chat."}` {
		t.Fatalf("the reply to a start is one fixed line for the user, nothing else: %s %v", raw, err)
	}
	for _, text := range []string{secret, "grok:x", "private capability"} {
		if strings.Contains(string(raw), text) {
			t.Fatalf("the startup text reached the reply: %s", raw)
		}
	}
}

func TestTheAdapterDeclaresNoProcessNames(t *testing.T) {
	if names := (Adapter{}).Descriptor().ProcessNames; len(names) != 0 {
		t.Fatalf("a process name makes a shared process (a daemon, another client's program) the owner of every chat: %v", names)
	}
}

func TestConfigDirFollowsGrokHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GROK_HOME", "")
	if got := (Adapter{}).ConfigDir(); got != filepath.Join(home, ".grok") {
		t.Fatalf("default folder: %q", got)
	}
	other := t.TempDir()
	t.Setenv("GROK_HOME", other)
	if got := (Adapter{}).ConfigDir(); got != other {
		t.Fatalf("GROK_HOME ignored: %q", got)
	}
	t.Setenv("GROK_HOME", "relative/path")
	if got := (Adapter{}).ConfigDir(); got != "" {
		t.Fatalf("a relative GROK_HOME is not a valid folder and never falls back: %q", got)
	}
}

func TestMessagesWaitForTheNextHook(t *testing.T) {
	adapter := Adapter{}
	if receipt := adapter.Deliver(context.Background(), model.Message{}, model.Session{}); receipt.Status != model.StatusPendingActivity {
		t.Fatalf("delivery: %+v", receipt)
	}
	caps := adapter.ReceiveCapabilities(model.Session{})
	if caps.IdleWake || caps.Delivery != "next_hook" || !caps.HookDelivery {
		t.Fatalf("capabilities: %+v", caps)
	}
	if _, err := os.Stat("."); err != nil {
		t.Fatal(err)
	}
}
