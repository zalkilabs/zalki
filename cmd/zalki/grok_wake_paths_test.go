package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/termtext"
)

func TestGrokHelperIncludesOnlyCustomStartupFlagsAfterTheCode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	defaults, err := config.ResolvePaths(config.Inputs{Home: home, LookupEnv: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	code := model.NewUUID()
	base := configuredGrok(home, config.Snapshot{}).StartInstruction(code)
	for _, tc := range []struct{ name, config, state, source, suffix string }{
		{"default pins", defaults.ConfigFile.Value, defaults.StateDir.Value, "flag", ""},
		{"custom state", defaults.ConfigFile.Value, "/test/state dir", "flag", " --state '/test/state dir'"},
		{"custom config", "/test/settings.json", defaults.StateDir.Value, "flag", " --config /test/settings.json"},
		{"environment only", "/test/settings.json", "/test/state", "env", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := config.Snapshot{Paths: config.Paths{ConfigFile: config.Value[string]{Value: tc.config, Source: tc.source}, StateDir: config.Value[string]{Value: tc.state, Source: tc.source}}}
			if got := configuredGrok(home, snapshot).StartInstruction(code); got != base+tc.suffix || !strings.HasSuffix(base, " grok-listen "+code) {
				t.Fatal("the selected paths did not preserve the helper prefix and single start code")
			}
		})
	}
}

type grokPathFixture struct {
	binary, state, config, chat string
	env                         []string
}

func newGrokPathFixture(t *testing.T) grokPathFixture {
	t.Helper()
	home := t.TempDir()
	f := grokPathFixture{binary: checkRealBinary(t), state: filepath.Join(home, "chat's state"), config: filepath.Join(home, "settings file.json"), chat: model.NewUUID()}
	dir := filepath.Join(home, ".grok")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rows := fmt.Sprintf(`[{"session_id":%q,"pid":%d,"pid_start":1,"cwd":"/workspace"}]`, f.chat, os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "active_sessions.json"), []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.config, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f.env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GROK_HOME=" + dir, "GROK_SESSION_ID=" + f.chat}
	return f
}

func (f grokPathFixture) hook(t *testing.T, event, tool string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"session_id": f.chat, "hook_event_name": event, "tool_name": tool, "cwd": "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	env := append([]string{"GROK_HOOK_EVENT=" + strings.ToLower(event)}, f.env...)
	out, _, status := runWithEnvironment(t, f.binary, env, string(raw), "--config", f.config, "--state", f.state, "hook", "--agent", "grok")
	if status != 0 {
		t.Fatalf("fixture hook %s exited %d", event, status)
	}
	return out
}

func (f grokPathFixture) listenCommand(t *testing.T, key, flags string) (string, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), f.binary, "--config", f.config, "--state", f.state, "mcp", "--client", "grok")
	cmd.Env = f.env
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal("the fixture MCP server did not start")
	}
	defer client.Close()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "listen", Arguments: map[string]any{"actor": "grok:" + f.chat, "capability": key}})
	if err != nil || result.IsError {
		t.Fatal("authenticated listen in the selected state failed")
	}
	data, _ := result.StructuredContent.(map[string]any)
	text, _ := data["data"].(string)
	_, command, ok := strings.Cut(text, "and do not wait for it: ")
	prefix := termtext.ShellQuote(f.binary) + " grok-listen "
	code, rest, _ := strings.Cut(strings.TrimPrefix(command, prefix), " ")
	if !ok || !strings.HasPrefix(command, prefix) || !model.IsCanonicalUUID(code) || rest != flags {
		t.Fatal("the command did not contain only the fixture binary, code and selected paths")
	}
	return command, code
}

func TestActualGrokHelperRedeemsTheCodeInThePinnedState(t *testing.T) {
	f := newGrokPathFixture(t)
	command, code := f.listenCommand(t, f.firstKey(t), "--config "+termtext.ShellQuote(f.config)+" --state "+termtext.ShellQuote(f.state))
	// A separate, empty state cannot take the offer or consume the correct state's code.
	out, _, status := runWithEnvironment(t, f.binary, f.env, "", "grok-listen", code)
	if status == 0 || !strings.Contains(out, "Zalki refused to listen") {
		t.Fatal("a helper in a different state was not refused")
	}
	f.hook(t, "Stop", "")
	f.requireWake(t, command)
}

func (f grokPathFixture) firstKey(t *testing.T) string {
	t.Helper()
	f.hook(t, "SessionStart", "")
	key := regexp.MustCompile(`private key is ([0-9a-f-]{72})`).FindStringSubmatch(f.hook(t, "PostToolUse", "zalki__list_agents"))
	if key == nil {
		t.Fatal("the fixture did not receive its own key")
	}
	return key[1]
}

func TestExplicitDefaultOverridesEnvironmentInTheReturnedHelper(t *testing.T) {
	for _, flag := range []string{"state", "config"} {
		t.Run(flag, func(t *testing.T) {
			f := newGrokPathFixture(t)
			home := filepath.Dir(f.config)
			otherConfig := f.config
			defaults, err := config.ResolvePaths(config.Inputs{Home: home, LookupEnv: func(string) (string, bool) { return "", false }})
			if err != nil {
				t.Fatal(err)
			}
			f.state, f.config = defaults.StateDir.Value, defaults.ConfigFile.Value
			if err := os.MkdirAll(filepath.Dir(f.config), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.config, []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			want := "--state " + termtext.ShellQuote(f.state)
			if flag == "state" {
				f.env = append(f.env, "ZALKI_STATE="+filepath.Join(home, "other state"))
			} else {
				if err := os.WriteFile(otherConfig, []byte(`{"messages":{"max_body_bytes":"invalid"}}`), 0600); err != nil {
					t.Fatal(err)
				}
				f.env = append(f.env, "ZALKI_CONFIG="+otherConfig)
				want = "--config " + termtext.ShellQuote(f.config)
			}
			command, _ := f.listenCommand(t, f.firstKey(t), want)
			f.hook(t, "Stop", "")
			f.requireWake(t, command)
		})
	}
}

func (f grokPathFixture) requireWake(t *testing.T, command string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, "/bin/sh", "-c", "exec "+command)
	child.Env = f.env
	var output bytes.Buffer
	child.Stdout = &output
	if err := child.Start(); err != nil {
		t.Fatal("fixture helper did not start")
	}
	done := make(chan struct{})
	var waitErr error
	go func() { waitErr = child.Wait(); close(done) }()
	defer func() { cancel(); <-done }()
	store := bus.StoreAt(f.state, bus.WithRegistry(adapters.Builtin()))
	peer, key, err := store.Register("grok", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := "grok:" + f.chat
	waitForGrokIdle(t, ctx, store, chat, done)
	msg, err := (&bus.Service{Store: store}).Send(ctx, bus.SendRequest{Actor: peer.ID, Capability: key, To: chat, Body: "path check"})
	if err != nil || msg.Status != model.StatusWakeWritten {
		t.Fatal("the selected state did not wake the helper")
	}
	<-done
	if waitErr != nil || !strings.HasPrefix(output.String(), "A Zalki message is waiting.") {
		t.Fatal("the real helper did not finish its wake")
	}
}

func waitForGrokIdle(t *testing.T, ctx context.Context, store bus.Store, chat string, done <-chan struct{}) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			t.Fatal("the helper exited before taking the lease in the selected state")
		case <-ctx.Done():
			t.Fatal("timed out waiting for the fixture helper")
		case <-tick.C:
		}
		rows, err := store.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == chat && row.Receive.IdleWake {
				return
			}
		}
	}
}
