package main

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func commandNames(root *cobra.Command) []string {
	names := make([]string, 0, len(root.Commands()))
	for _, c := range root.Commands() {
		names = append(names, c.Name())
	}
	return names
}

// The helper command exists only for a registry that has the client: with the built-in registry (which does
// not hold the client) the command line is exactly what it was.
func TestTheGrokWakeHelperCommandExistsOnlyWhereTheClientIsKnown(t *testing.T) {
	plain := &cobra.Command{Use: "zalki"}
	addGrokListen(plain, &commandOptions{registry: adapters.Builtin()})
	if got := commandNames(plain); len(got) != 0 {
		t.Fatalf("the built-in registry gained commands: %v", got)
	}
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	with := &cobra.Command{Use: "zalki"}
	addGrokListen(with, &commandOptions{registry: registry})
	if got := commandNames(with); len(got) != 1 || got[0] != "grok-listen" {
		t.Fatalf("commands: %v", got)
	}
	if !with.Commands()[0].Hidden {
		t.Fatal("the helper command is listed in the help")
	}
}

// Without the chat's own variable, or without exactly one start code, the command refuses before it touches
// any state.
func TestTheGrokWakeHelperNeedsItsChatAndOneStartCode(t *testing.T) {
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{"no code": {"grok-listen"}, "two codes": {"grok-listen", "a", "b"}, "no chat": {"grok-listen", "code"}} {
		root := &cobra.Command{Use: "zalki", SilenceErrors: true, SilenceUsage: true}
		addGrokListen(root, &commandOptions{registry: registry})
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(args)
		t.Setenv("GROK_SESSION_ID", "")
		if err := root.Execute(); err == nil {
			t.Errorf("%s: no error", name)
		}
		if out.Len() != 0 {
			t.Errorf("%s: output %q", name, out.String())
		}
	}
}

// fakeListenPort records what the helper asks for and refuses it.
type fakeListenPort struct {
	store                 bus.Store
	registry              *agent.Registry
	kind, chat, startCode string
}

func (f *fakeListenPort) TrackRuntime(role, actor string) (*bus.RuntimeLease, error) {
	return f.store.TrackRuntime(role, actor)
}

func (f *fakeListenPort) AcquireListenerLeaseByNonce(kind, chat, startCode string) (*bus.Lease, error) {
	f.kind, f.chat, f.startCode = kind, chat, startCode
	return nil, model.NewError(model.CodeUnauthorized, "refused")
}

func (f *fakeListenPort) Registry() *agent.Registry { return f.registry }

// The helper asks for the lease of the chat named by its variable, with the start code of its argument and
// no other way in, and a refusal is one fixed sentence.
func TestTheGrokWakeHelperPresentsTheChatAndItsStartCode(t *testing.T) {
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	const chat = "11111111-2222-4333-8444-555555555555"
	port := &fakeListenPort{store: bus.StoreAt(filepath.Join(t.TempDir(), "state"), bus.WithRegistry(registry)), registry: registry}
	cmd := &cobra.Command{Use: "zalki"}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runGrokListen(cmd, port, chat, "code-1"); err == nil {
		t.Fatal("a refused helper returned no error")
	} else if port.chat == "" {
		t.Fatalf("the helper never asked: %v", err)
	}
	if port.kind != "grok" || port.chat != chat || port.startCode != "code-1" {
		t.Fatalf("the helper asked for %q %q %q", port.kind, port.chat, port.startCode)
	}
	if out.String() != "Zalki refused to listen: the start code is wrong, was used or has expired.\n" {
		t.Fatalf("output %q", out.String())
	}
}
