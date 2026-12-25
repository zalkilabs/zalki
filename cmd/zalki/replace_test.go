package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/ownergate"
)

// replaceState is a state with three chats that run in one folder.
func replaceState(t *testing.T) (state string, ids [3]string) {
	t.Helper()
	state = filepath.Join(t.TempDir(), "state")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"00000000-0000-4000-8000-000000000011", "00000000-0000-4000-8000-000000000012", "00000000-0000-4000-8000-000000000013"} {
		session, _, err := store.Register("codex", id, "/work/app", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = session.ID
	}
	return state, ids
}

func replacementFiles(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "replacements"))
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

func TestReplaceAsksWithBothFullIDsAndThenReplaces(t *testing.T) {
	state, ids := replaceState(t)
	gate := &fakeGate{allowed: true, method: "terminal"}
	useGate(t, gate)
	out, err := runName(t, state, "replace", ids[0], ids[1])
	if err != nil || out != "Done. "+ids[0]+" is replaced by "+ids[1]+".\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if len(gate.asked) != 1 {
		t.Fatalf("asked %d times", len(gate.asked))
	}
	asked := gate.asked[0]
	if len(asked.Screen) != 2 || !strings.HasPrefix(asked.Screen[0], "Old  "+ids[0]+"  codex  ") || !strings.HasPrefix(asked.Screen[1], "New  "+ids[1]+"  codex  ") ||
		!strings.Contains(asked.Screen[0], "/work/app") || asked.Question != "Retire the old address? [y/N]" ||
		!strings.Contains(asked.Reason, ids[0]) || !strings.Contains(asked.Reason, ids[1]) {
		t.Fatalf("request = %+v", asked)
	}
	files := replacementFiles(t, state)
	if len(files) != 1 || !strings.HasPrefix(files[0], "codex_00000000-0000-4000-8000-000000000011") {
		t.Fatalf("files: %v", files)
	}
	if record, err := os.ReadFile(filepath.Join(state, "replacements", files[0])); err != nil || !strings.Contains(string(record), `"proof": "terminal"`) {
		t.Fatalf("the record does not name how the owner answered: %s, %v", record, err)
	}
}

func TestReplaceWithANameAsksAboutTheNameAndRoutesIt(t *testing.T) {
	state, ids := replaceState(t)
	gate := &fakeGate{allowed: true, method: "terminal"}
	useGate(t, gate)
	out, err := runName(t, state, "replace", "--name", "web-app", ids[0], ids[1])
	if err != nil || out != "Done. \"web-app\" reaches "+ids[1]+".\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if got := gate.asked[0].Question; got != `Route "web-app" to the new chat and retire the old address? [y/N]` {
		t.Fatalf("question = %q", got)
	}
	files := replacementFiles(t, state)
	if len(files) != 1 {
		t.Fatalf("files: %v", files)
	}
	record, err := os.ReadFile(filepath.Join(state, "replacements", files[0]))
	if err != nil || !strings.Contains(string(record), `"name": "web-app"`) {
		t.Fatalf("record = %s, %v", record, err)
	}
}

func TestReplaceThatIsDeclinedChangesNothing(t *testing.T) {
	state, ids := replaceState(t)
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrDeclined})
	out, err := runName(t, state, "replace", ids[0], ids[1])
	if !errors.Is(err, errReported) || out != "Nothing changed.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if files := replacementFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestReplaceWithoutATerminalOrInAnAgentChatChangesNothing(t *testing.T) {
	state, ids := replaceState(t)
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrNoTerminal})
	if _, err := runName(t, state, "replace", ids[0], ids[1]); err == nil || err.Error() != "Run this in your own terminal." {
		t.Fatalf("no terminal: %v", err)
	}
	useGate(t, &fakeGate{allowed: true, err: ownergate.ErrAgentChat})
	if _, err := runName(t, state, "replace", ids[0], ids[1]); !errors.Is(err, ownergate.ErrAgentChat) {
		t.Fatalf("agent chat: %v", err)
	}
	if files := replacementFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestReplaceThatIsRefusedBeforeTheQuestionDoesNotAsk(t *testing.T) {
	state, ids := replaceState(t)
	useGate(t, &fakeGate{}) // fails if asked
	missing := "codex:00000000-0000-4000-8000-0000000000ff"
	for _, args := range [][]string{
		{"replace", ids[0], ids[0]},
		{"replace", ids[0]},
		{"replace", ids[0], ids[1], ids[2]},
		{"replace", missing, ids[1]},
		{"replace", ids[0], missing},
		{"replace", "web-app", ids[1]},
		{"replace", ids[0], "web-app"},
		{"replace", "--name", "codex:web", ids[0], ids[1]},
		{"replace", "--name", ids[2], ids[0], ids[1]},
	} {
		if out, err := runName(t, state, args...); err == nil {
			t.Fatalf("%v: out = %q, want an error", args, out)
		}
	}
	if files := replacementFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}

func TestReplaceThatIsAlreadyDoneDoesNotAsk(t *testing.T) {
	state, ids := replaceState(t)
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "replace", ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	useGate(t, &fakeGate{})
	out, err := runName(t, state, "replace", ids[0], ids[1])
	if err != nil || out != "Already done.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
}

// A crash after the record was written leaves the old chat not retired. Here the
// sessions folder cannot be written, so the first run stops at that point.
func TestReplaceAgainFinishesWhatACrashLeftAndAsksNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder that cannot be written does not stop root")
	}
	state, ids := replaceState(t)
	sessions := filepath.Join(state, "sessions")
	if err := os.Chmod(sessions, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sessions, 0o700) })
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "replace", ids[0], ids[1]); err == nil {
		t.Fatal("the first run did not stop")
	}
	if files := replacementFiles(t, state); len(files) != 1 {
		t.Fatalf("the record is not there: %v", files)
	}
	if sessionRetired(t, sessions, ids[0]) {
		t.Fatal("the old chat is retired before the second run")
	}
	if err := os.Chmod(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	useGate(t, &fakeGate{}) // fails if asked
	out, err := runName(t, state, "replace", ids[0], ids[1])
	if err != nil || out != "Already done.\n" {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if !sessionRetired(t, sessions, ids[0]) {
		t.Fatal("the second run did not retire the old chat")
	}
}

// sessionRetired reads the stored row of the chat with the given ID.
func sessionRetired(t *testing.T, folder, id string) bool {
	t.Helper()
	uuid := id[strings.Index(id, ":")+1:]
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(folder, e.Name()))
		if err != nil || !strings.Contains(string(data), uuid) {
			continue
		}
		return strings.Contains(string(data), `"retired": true`)
	}
	t.Fatalf("no row for %s", id)
	return false
}

// repairPort is a store whose commit can fail, and that counts its calls.
type repairPort struct {
	err   error
	calls []string
}

func (p *repairPort) CommitReplace(_ bus.ReplacePlan, proof string) error {
	p.calls = append(p.calls, proof)
	return p.err
}

func TestReplaceThatIsDoneRepairsBeforeItReportsSuccess(t *testing.T) {
	useGate(t, &fakeGate{}) // fails if asked
	plan := bus.ReplacePlan{Done: true, Old: bus.ReplaceChat{ID: "codex:one"}, New: bus.ReplaceChat{ID: "codex:two"}}
	var out bytes.Buffer
	command := &cobra.Command{}
	command.SetOut(&out)
	port := &repairPort{}
	if err := changeReplacement(command, port, plan, nil); err != nil || out.String() != "Already done.\n" || len(port.calls) != 1 || port.calls[0] != "" {
		t.Fatalf("out = %q, err = %v, calls = %q", out.String(), err, port.calls)
	}
	out.Reset()
	port = &repairPort{err: errors.New("cannot retire")}
	if err := changeReplacement(command, port, plan, nil); err == nil || out.Len() != 0 {
		t.Fatalf("a repair error printed %q, err = %v", out.String(), err)
	}
}

func TestReplaceAChatThatWasReplacedAlreadyIsRefusedBeforeTheQuestion(t *testing.T) {
	state, ids := replaceState(t)
	useGate(t, &fakeGate{allowed: true, method: "terminal"})
	if _, err := runName(t, state, "replace", ids[0], ids[1]); err != nil {
		t.Fatal(err)
	}
	useGate(t, &fakeGate{})
	if out, err := runName(t, state, "replace", ids[0], ids[2]); err == nil {
		t.Fatalf("out = %q, want an error", out)
	}
	if files := replacementFiles(t, state); len(files) != 1 {
		t.Fatalf("files: %v", files)
	}
}

func TestReplaceScreenIsPlainForHostileChatText(t *testing.T) {
	hostile := "a\x1b[31m red \u202e name"
	plan := bus.ReplacePlan{
		Name: hostile,
		Old:  bus.ReplaceChat{ID: "codex:one", Kind: "codex", CWD: "/work/" + hostile, Name: hostile, State: "ready"},
		New:  bus.ReplaceChat{ID: "codex:two", Kind: "codex", CWD: "/work/app", Name: "", State: "busy"},
	}
	request := replaceRequest(plan, "/home/owner")
	text := request.Question + request.Reason + strings.Join(request.Screen, "")
	if strings.ContainsAny(text, "\x1b\u202e") {
		t.Fatalf("a control character reached the screen: %q", text)
	}
	if !strings.HasPrefix(request.Screen[1], "New  codex:two  codex  /work/app  -  busy") {
		t.Fatalf("screen = %q", request.Screen)
	}
}

func TestReplaceIsAReservedCoreCommand(t *testing.T) {
	root := newRootCommand(t.TempDir())
	if !rootCommandReserved(root, "replace") {
		t.Fatal("a plugin could take the replace command")
	}
}

// The real binary, run with no terminal, refuses and changes nothing.
func TestReplaceInTheRealBinaryNeedsATerminal(t *testing.T) {
	binary := checkRealBinary(t)
	state, ids := replaceState(t)
	for _, env := range [][]string{nil, {"CLAUDECODE=1"}, {"ZALKI_ACTOR=" + ids[2]}} {
		cmd := exec.CommandContext(t.Context(), binary, "--state", state, "--log-level", "off", "replace", ids[0], ids[1])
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
	if files := replacementFiles(t, state); len(files) != 0 {
		t.Fatalf("files: %v", files)
	}
}
