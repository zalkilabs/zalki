package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/ownergate"
)

// fakeGate answers like an owner, and records what it was asked.
type fakeGate struct {
	method  string
	err     error
	asked   []ownergate.Request
	allowed bool // false: the test fails if the gate is asked
	t       *testing.T
}

func (g *fakeGate) Confirm(_ context.Context, r ownergate.Request) (string, error) {
	g.t.Helper()
	if !g.allowed {
		g.t.Fatalf("the owner was asked: %+v", r)
	}
	g.asked = append(g.asked, r)
	return g.method, g.err
}

func useGate(t *testing.T, gate *fakeGate) {
	t.Helper()
	gate.t = t
	previous := newOwnerGate
	newOwnerGate = func() ownergate.Gate { return gate }
	t.Cleanup(func() { newOwnerGate = previous })
}

func nameState(t *testing.T) (state string, ids [2]string) {
	t.Helper()
	state = filepath.Join(t.TempDir(), "state")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"} {
		session, _, err := store.Register("codex", id, "/work/studio", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = session.ID
	}
	return state, ids
}

func runName(t *testing.T, state string, args ...string) (string, error) {
	t.Helper()
	out, _, err := executeBare(t, t.TempDir(), "", append([]string{"--state", state, "--log-level", "off"}, args...)...)
	return out, err
}

func nameFiles(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "names"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		files = append(files, e.Name())
	}
	return files
}

func TestNameAsksWithTheFullIDAndThenGivesTheName(t *testing.T) {
	state, ids := nameState(t)
	gate := &fakeGate{allowed: true, method: "terminal"}
	useGate(t, gate)
	out, err := runName(t, state, "name", ids[0], "web-app")
	if err != nil || out != "Done. \"web-app\" reaches "+ids[0]+".\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if len(gate.asked) != 1 {
		t.Fatalf("asked %d times", len(gate.asked))
	}
	asked := gate.asked[0]
	if len(asked.Screen) != 1 || !strings.HasPrefix(asked.Screen[0], "Chat  "+ids[0]+"  codex  ") || !strings.Contains(asked.Screen[0], "/work/studio") ||
		asked.Question != `Give the name "web-app" to this chat? [y/N]` || !strings.Contains(asked.Reason, ids[0]) {
		t.Fatalf("request = %+v", asked)
	}
	list, err := runName(t, state, "name")
	if err != nil || !strings.Contains(list, "NAME") || !strings.Contains(list, "web-app  "+ids[0]) {
		t.Fatalf("list = %q, %v", list, err)
	}
}

func TestNameThatIsDeclinedChangesNothing(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrDeclined})
	out, err := runName(t, state, "name", ids[0], "studio")
	if !errors.Is(err, errReported) || out != "Nothing changed.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestNameWithoutATerminalOrInAnAgentChatChangesNothing(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrNoTerminal})
	if _, err := runName(t, state, "name", ids[0], "studio"); err == nil || err.Error() != "Run this in your own terminal." {
		t.Fatalf("no terminal: %v", err)
	}
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrAgentChat})
	if _, err := runName(t, state, "name", ids[0], "studio"); !errors.Is(err, ownergate.ErrAgentChat) {
		t.Fatalf("agent chat: %v", err)
	}
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestNameThatIsRefusedBeforeTheQuestionDoesNotAsk(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{}) // fails if asked
	for _, args := range [][]string{
		{"name", ids[0], ids[1]},
		{"name", ids[0], "codex:studio"},
		{"name", "codex:00000000-0000-4000-8000-0000000000ff", "studio"},
		{"name", ids[0]},
		{"name", "--remove", "studio", ids[0], "x"},
		{"name", "--remove", "nobody"},
	} {
		if out, err := runName(t, state, args...); err == nil {
			t.Fatalf("%v: out = %q, want an error", args, out)
		}
	}
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestNameThatIsAlreadyDoneDoesNotAsk(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "name", ids[0], "studio"); err != nil {
		t.Fatal(err)
	}
	useGate(t, &fakeGate{})
	out, err := runName(t, state, "name", ids[0], "studio")
	if err != nil || out != "Already done.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

func TestNameRemovalAsksAndThenRemoves(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "name", ids[0], "studio"); err != nil {
		t.Fatal(err)
	}
	gate := &fakeGate{allowed: true, method: "terminal"}
	useGate(t, gate)
	out, err := runName(t, state, "name", "--remove", "studio")
	if err != nil || out != "Done. \"studio\" is removed.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if got := gate.asked[0]; got.Question != `Take the name "studio" away? [y/N]` || !strings.Contains(got.Screen[0], ids[0]) {
		t.Fatalf("request = %+v", got)
	}
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
	if out, err := runName(t, state, "name"); err != nil || out != "No names.\n" {
		t.Fatalf("list = %q, %v", out, err)
	}
}

func TestNameTextIsPlainForAHostileName(t *testing.T) {
	state, ids := nameState(t)
	gate := &fakeGate{allowed: true, err: ownergate.ErrDeclined}
	useGate(t, gate)
	_, _ = runName(t, state, "name", ids[0], "a\x1b[31mred")
	if len(gate.asked) != 0 {
		t.Fatalf("a name with a control character reached the question: %+v", gate.asked)
	}
	gate.err = ownergate.ErrDeclined
	_, _ = runName(t, state, "name", ids[0], "plain \u202e name")
	for _, r := range gate.asked {
		if strings.ContainsAny(r.Question+strings.Join(r.Screen, ""), "\x1b\u202e") {
			t.Fatalf("a control character reached the screen: %q", r)
		}
	}
}

// Nothing can skip the question: each command has only the flags below, and the
// code has no switch, flag or variable that answers for the owner.
func TestNothingSkipsTheOwnerQuestion(t *testing.T) {
	root := newRootCommand(t.TempDir())
	for _, c := range []struct {
		name  string
		flags []string
		file  string
	}{{"name", []string{"remove"}, "name.go"}, {"replace", []string{"name"}, "replace.go"}} {
		command, _, err := root.Find([]string{c.name})
		if err != nil || command == root {
			t.Fatalf("no %s command: %v", c.name, err)
		}
		var flags []string
		command.Flags().VisitAll(func(f *pflag.Flag) { flags = append(flags, f.Name) })
		slices.Sort(flags)
		if !slices.Equal(flags, c.flags) {
			t.Fatalf("%s flags = %v", c.name, flags)
		}
	}
	for _, f := range []string{"yes", "force", "y"} {
		if root.PersistentFlags().Lookup(f) != nil {
			t.Fatalf("root has --%s", f)
		}
	}
	for _, file := range []string{"name.go", "replace.go", "../../internal/ownergate/gate.go", "../../internal/ownergate/terminal.go"} {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(source)
		for _, banned := range []string{`"yes"`, `"force"`, `Getenv(`, `Environ(`, `ZALKI_YES`, `ZALKI_ASSUME`} {
			if strings.Contains(text, banned) {
				t.Fatalf("%s contains %s", file, banned)
			}
		}
	}
	terminal, err := os.ReadFile("../../internal/ownergate/terminal.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(terminal), "= os.LookupEnv") != 1 || strings.Contains(string(terminal), "os.Stdin.Read") || strings.Contains(string(terminal), "bufio") {
		t.Fatal("the gate must read variable names once and read the key only from the terminal")
	}
}

func TestNameIsAReservedCoreCommand(t *testing.T) {
	root := newRootCommand(t.TempDir())
	if !rootCommandReserved(root, "name") {
		t.Fatal("a plugin could take the name command")
	}
}

// The real binary, run with no terminal, refuses and changes nothing.
func TestNameInTheRealBinaryNeedsATerminal(t *testing.T) {
	binary := checkRealBinary(t)
	state, ids := nameState(t)
	for _, env := range [][]string{nil, {"CLAUDECODE=1"}, {"ZALKI_ACTOR=" + ids[1]}} {
		cmd := exec.CommandContext(t.Context(), binary, "--state", state, "--log-level", "off", "name", ids[0], "studio")
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = strings.NewReader("y\ny\n")
		var out, diagnostic bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diagnostic
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || out.Len() != 0 || !strings.HasPrefix(diagnostic.String(), "zalki: ") {
			t.Fatalf("env %v: err = %v, out = %q, stderr = %q", env, err, out.String(), diagnostic.String())
		}
	}
	if files := nameFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestNameListShowsSkippedFilesWhenNoValidNameIsLeft(t *testing.T) {
	state, ids := nameState(t)
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "name", ids[0], "studio"); err != nil {
		t.Fatal(err)
	}
	files := nameFiles(t, state)
	if len(files) != 1 {
		t.Fatalf("files: %v", files)
	}
	if err := os.WriteFile(filepath.Join(state, "names", files[0]), []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "No names.\n1 name files were not valid and are skipped.\n"
	if out, err := runName(t, state, "name"); err != nil || out != want {
		t.Fatalf("list = %q, %v", out, err)
	}
}
