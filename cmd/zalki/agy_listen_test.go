package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
)

const (
	agyTestChat  = "00000000-0000-4000-8000-0000000000a1"
	agyOtherChat = "00000000-0000-4000-8000-0000000000a2"
	agyToken     = "csrf-test-token-7f3a"
)

// helperPID is the process id of the helper that the state names, or 0.
func helperPID(t *testing.T, state string) int {
	t.Helper()
	if rows := helperRows(state); len(rows) > 0 {
		return rows[0].PID
	}
	return 0
}

// helperRows are the runtime records of the helpers that the state names.
func helperRows(state string) []bus.RuntimeInfo {
	var rows []bus.RuntimeInfo
	entries, _ := os.ReadDir(filepath.Join(state, "runtimes"))
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(state, "runtimes", entry.Name()))
		if err != nil {
			continue
		}
		var info bus.RuntimeInfo
		if json.Unmarshal(raw, &info) == nil && info.Role == "agy_listener" {
			rows = append(rows, info)
		}
	}
	return rows
}

// sessionOf reads the session record of the chat.
func sessionOf(t *testing.T, state, conversation string) model.Session {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(state, "sessions", "antigravity_"+conversation+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var session model.Session
	if err := json.Unmarshal(raw, &session); err != nil {
		t.Fatal(err)
	}
	return session
}

// nothingNamesTheServer fails when a file under the state folder, or the given
// output, holds the address or the token of the server.
func nothingNamesTheServer(t *testing.T, state string, address string, outputs ...string) {
	t.Helper()
	for _, text := range outputs {
		if strings.Contains(text, address) || strings.Contains(text, agyToken) {
			t.Fatalf("an output names the server: %q", text)
		}
	}
	err := filepath.WalkDir(state, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(path, agyToken) {
			t.Fatalf("a path names the token: %s", path)
		}
		if entry.Type().IsRegular() {
			raw, readErr := os.ReadFile(path)
			if readErr == nil && (strings.Contains(string(raw), address) || strings.Contains(string(raw), agyToken)) {
				t.Fatalf("%s names the server", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// chatUnder starts a client process with one registered chat that is on screen.
func chatUnder(ctx context.Context, t *testing.T, w *agyWorld, exe string) *fakeAgy {
	t.Helper()
	a := startFakeAgy(ctx, t, exe)
	w.hook(t, a, "SessionStart", agyTestChat)
	w.offer(t, a, agyTestChat) // real model-call and stop hooks, empty inbox
	return a
}

func agyWaitFor(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestBinaryAgyListenWakesTheChatOnScreenOnlyAndEndsWithItsClient(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	exe := copyAsAgy(t)
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, exe)
	started := w.start(t, a, w.shellEnv(a, address, agyToken))
	if started.Code != 0 || started.Out != "ZALKI_AGY_WAKE_READY\n" {
		t.Fatalf("start: %+v", started)
	}
	pid := checkHelperLives(t, w)
	send := newAgySender(ctx, t, w)
	// A message wakes the chat on screen, once, with the fixed text.
	send("first")
	agyWaitFor(t, "the first wake", 15*time.Second, func() bool { return wakeCallsOf(t, address) == 1 })
	checkWakeCalls(t, address)
	// The woken turn takes the message: the chat's model call runs its hook.
	w.turn(t, a, agyTestChat)

	// Another chat of the same client process comes on screen: the first chat is
	// not woken any more, however many messages wait for it.
	time.Sleep(5500 * time.Millisecond) // past the window in which wakes merge
	w.hook(t, a, "SessionStart", agyOtherChat)
	w.turn(t, a, agyOtherChat)
	send("second")
	time.Sleep(1500 * time.Millisecond)
	if wakeCallsOf(t, address) != 1 {
		t.Fatal("a chat that is not on screen was woken")
	}
	// It is woken again when it comes back on screen.
	w.turn(t, a, agyTestChat)
	send("third")
	agyWaitFor(t, "the wake of the chat back on screen", 15*time.Second, func() bool { return wakeCallsOf(t, address) == 2 })

	nothingNamesTheServer(t, w.state, address, started.Out)
	a.stop(t)
	if !processGoneWithin(pid, 12*time.Second) {
		t.Fatal("the helper did not end with its client process")
	}
	if sessionOf(t, w.state, agyTestChat).Listener != nil {
		t.Fatal("the lease was not released")
	}
}

// turn is one model call of the chat and the end of its turn.
func (w *agyWorld) turn(t *testing.T, a *fakeAgy, chat string) {
	t.Helper()
	w.hook(t, a, "PreInvocation", chat)
	w.hook(t, a, "Stop", chat)
}

// checkHelperLives checks that the helper outlived its start command, leads a
// session of its own and is recorded as the chat's listener. It returns its id.
func checkHelperLives(t *testing.T, w *agyWorld) int {
	t.Helper()
	pid := helperPID(t, w.state)
	if pid == 0 || processGoneWithin(pid, 300*time.Millisecond) {
		t.Fatalf("the helper (%d) did not survive the command that started it", pid)
	}
	if sid, err := unix.Getsid(pid); err != nil || sid != pid {
		t.Fatalf("the helper is not the leader of a session of its own: session %d, helper %d (%v)", sid, pid, err)
	}
	if sessionOf(t, w.state, agyTestChat).Listener == nil {
		t.Fatal("the chat records no listener")
	}
	return pid
}

// newAgySender returns a function that sends a message to the chat from a Codex
// session of the same state.
func newAgySender(ctx context.Context, t *testing.T, w *agyWorld) func(string) {
	t.Helper()
	store := bus.StoreAt(w.state, bus.WithRegistry(adapters.Builtin()))
	service := &bus.Service{Store: store}
	sender, key, err := store.Register("codex", "00000000-0000-4000-8000-0000000000b1", "/w", nil)
	if err != nil {
		t.Fatal(err)
	}
	return func(body string) {
		t.Helper()
		if _, err := service.Send(ctx, bus.SendRequest{Actor: sender.ID, Capability: key, To: "antigravity:" + agyTestChat, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
}

// checkWakeCalls checks the two calls of the fake server so far: the start check
// and one wake with the fixed text, each with exactly the two server variables.
func checkWakeCalls(t *testing.T, address string) {
	t.Helper()
	calls := callsOf(t, address)
	if len(calls) != 2 {
		t.Fatalf("%d calls, want the start check and one wake: %v", len(calls), calls)
	}
	wantText := "[Zalki] New messages were delivered to this chat. Read them in the Zalki system message of this turn and handle them."
	if got, _ := calls[1]["args"].([]any); len(got) != 3 || got[0] != "send-message" || got[1] != agyTestChat || got[2] != wantText {
		t.Fatalf("the wake call %v", calls[1])
	}
	for _, call := range calls {
		var names []string
		for _, name := range call["env"].([]any) {
			if name != "__CF_USER_TEXT_ENCODING" {
				names = append(names, name.(string))
			}
		}
		if strings.Join(names, ",") != "ANTIGRAVITY_CSRF_TOKEN,ANTIGRAVITY_LS_ADDRESS" {
			t.Fatalf("a call got the variables %v", names)
		}
	}
}

// agyRefusal is one way to start the helper that must be refused with one fixed
// line. act changes the setup or runs the start; kept says that the offer must
// still be there afterwards.
type agyRefusal struct {
	name, reason string
	act          func(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult
	kept         bool
}

func shellEnvOf(w *agyWorld, a *fakeAgy, address string) []string {
	return w.shellEnv(a, address, agyToken)
}

func startWithExtraFlag(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	return w.start(t, a, shellEnvOf(w, a, address), "--state", filepath.Join(w.home, "other"))
}

func startWithRepeatedPinnedFlag(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	words := append([]string{w.binary, "--state", filepath.Join(w.home, "other")}, w.pinned...)
	return w.runStart(t, a, shellEnvOf(w, a, address), append(words, "agy-listen", "--start")...)
}

func startWithRepeatedConfig(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	words := append([]string{w.binary, "--config", filepath.Join(w.home, "other.json")}, w.pinned...)
	return w.runStart(t, a, shellEnvOf(w, a, address), append(words, "agy-listen", "--start")...)
}

func startWithExtraLogLevel(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	return w.start(t, a, shellEnvOf(w, a, address), "--log-level", "debug")
}

func startWithoutPinnedArguments(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	return w.runStart(t, a, shellEnvOf(w, a, address), w.binary, "agy-listen", "--start")
}

func startWithoutToken(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	return w.start(t, a, w.shellEnv(a, address, ""))
}

func startWithAgentAPI(exe string) func(*testing.T, *agyWorld, *fakeAgy, string) agyCommandResult {
	return func(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
		t.Helper()
		return w.start(t, a, append(shellEnvOf(w, a, address), "ANTIGRAVITY_AGENTAPI_EXE="+exe))
	}
}

func startWithLinkToAnotherProgram(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	link := filepath.Join(w.home, "agy-link")
	if err := os.Symlink("/bin/sh", link); err != nil {
		t.Fatal(err)
	}
	return startWithAgentAPI(link)(t, w, a, address)
}

func startWithIdleWakeOff(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
	t.Helper()
	if err := os.WriteFile(w.config, []byte(`{"antigravity":{"idle_wake":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return w.start(t, a, shellEnvOf(w, a, address))
}

func startWithServerMode(mode string) func(*testing.T, *agyWorld, *fakeAgy, string) agyCommandResult {
	return func(t *testing.T, w *agyWorld, a *fakeAgy, address string) agyCommandResult {
		t.Helper()
		if err := os.WriteFile(address+".mode", []byte(mode), 0o600); err != nil {
			t.Fatal(err)
		}
		return w.start(t, a, shellEnvOf(w, a, address))
	}
}

func agyRefusals() []agyRefusal {
	return []agyRefusal{
		{"an extra flag after --start", agyReasonArgv, startWithExtraFlag, true},
		{"a repeated pinned flag", agyReasonArgv, startWithRepeatedPinnedFlag, true},
		{"a repeated --config", agyReasonArgv, startWithRepeatedConfig, true},
		{"an extra --log-level after --start", agyReasonArgv, startWithExtraLogLevel, true},
		{"no pinned arguments", agyReasonArgv, startWithoutPinnedArguments, true},
		{"a missing token", agyReasonNoChat, startWithoutToken, true},
		{"another program as the agentapi command", agyReasonExe, startWithAgentAPI("/bin/sh"), true},
		{"a relative agentapi command", agyReasonExe, startWithAgentAPI("agy"), true},
		{"a link to another program", agyReasonExe, startWithLinkToAnotherProgram, true},
		{"idle wake turned off", agyReasonOff, startWithIdleWakeOff, true},
		{"a server inside the sandbox", "the helper runs inside the terminal sandbox", startWithServerMode("sandbox"), false},
		{"a server that quit", "Antigravity is no longer running", startWithServerMode("refused"), false},
	}
}

// The helper checks the connection of its chat before it reports, and a slow
// server holds it for about six seconds. The start gives up when its wait is
// over, not before and not after: with a wait of one second it fails at once,
// and the failure names the command that sets a longer wait.
func TestBinaryAgyListenGivesUpWhenTheWaitOfTheSettingIsOver(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, copyAsAgy(t))
	if err := os.WriteFile(w.config, []byte(`{"antigravity":{"helper_start_wait":"1s"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(address+".mode", []byte("slow"), 0o600); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	result := w.start(t, a, shellEnvOf(w, a, address))
	waited := time.Since(began)
	const want = "ZALKI_AGY_WAKE_FAILED the helper did not start in time; to wait longer, run: zalki config set antigravity.helper_start_wait 60s\n"
	if result.Code != 1 || result.Out != want {
		t.Fatalf("result %+v, want exit 1 and %q", result, want)
	}
	if waited > 4*time.Second {
		t.Fatalf("the start waited %v, want about the 1 s of the setting", waited)
	}
	if pid := helperPID(t, w.state); pid != 0 && !processGoneWithin(pid, 3*time.Second) {
		t.Fatalf("a helper (%d) was left running after the wait ended", pid)
	}
}

// With no setting, the start waits long enough for a slow server: the helper
// reports after about six seconds, and the start says that the helper is ready.
func TestBinaryAgyListenWaitsForASlowHelperByDefault(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, copyAsAgy(t))
	if err := os.WriteFile(address+".mode", []byte("slow"), 0o600); err != nil {
		t.Fatal(err)
	}
	if started := w.start(t, a, shellEnvOf(w, a, address)); started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("a slow helper was not waited for: %+v", started)
	}
}

// Every refusal prints one fixed line, leaves the offer for the right caller
// where the caller is the wrong one, and never names the server.
func TestBinaryAgyListenRefusals(t *testing.T) {
	for _, test := range agyRefusals() {
		t.Run(test.name, func(t *testing.T) { checkAgyRefusal(t, test) })
	}
}

func checkAgyRefusal(t *testing.T, test agyRefusal) {
	t.Helper()
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	exe := copyAsAgy(t)
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, exe)
	result := test.act(t, w, a, address)
	if want := agyFailedLine + " " + test.reason + "\n"; result.Code != 1 || result.Out != want {
		t.Fatalf("result %+v, want exit 1 and %q", result, want)
	}
	nothingNamesTheServer(t, w.state, address, result.Out)
	if pid := helperPID(t, w.state); pid != 0 && !processGoneWithin(pid, 3*time.Second) {
		t.Fatalf("a helper (%d) was left running after a refused start", pid)
	}
	if sessionOf(t, w.state, agyTestChat).Listener != nil {
		t.Fatal("a refused start left a listener")
	}
	if !test.kept {
		return
	}
	if err := os.Remove(w.config); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if started := w.start(t, a, shellEnvOf(w, a, address)); started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("the offer did not survive the refusal: %+v", started)
	}
}

// The hook offers the helper to a chat with the one exact command, and that
// command, run as the chat runs it, starts the helper: the text of the hook and
// the helper's own check cannot differ. The offer is made once.
func TestBinaryTheOfferOfTheHookStartsTheHelper(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	a := startFakeAgy(ctx, t, copyAsAgy(t))
	address := filepath.Join(t.TempDir(), "ls")
	w.hook(t, a, "SessionStart", agyTestChat)
	words := offeredCommand(t, w.hookOutput(t, a))
	if len(words) != 7 || words[0] != w.binary || words[5] != "agy-listen" || words[6] != "--start" {
		t.Fatalf("the command is %q", words)
	}
	// A second model call does not offer again while the offer is open.
	if again := w.hookOutput(t, a); strings.Contains(again, "agy-listen") {
		t.Fatalf("the offer was made twice: %s", again)
	}
	w.hook(t, a, "Stop", agyTestChat)
	startByHand(t, w, a, address, words)
}

// The helper that the offered command starts is waited for like any other: when
// the cleanup of the test has run, the helper is gone, so it cannot write to a
// folder that the test removes.
func TestTheHelperOfTheOfferedCommandEndsWithTheCleanupOfItsTest(t *testing.T) {
	var started []bus.RuntimeInfo
	t.Run("offered command", func(t *testing.T) {
		w := newAgyWorld(t)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		a := startFakeAgy(ctx, t, copyAsAgy(t))
		w.hook(t, a, "SessionStart", agyTestChat)
		words := offeredCommand(t, w.hookOutput(t, a))
		w.hook(t, a, "Stop", agyTestChat)
		startByHand(t, w, a, filepath.Join(t.TempDir(), "ls"), words)
		started = append(started, w.helpers...) // the client process is still running
	})
	if len(started) != 1 {
		t.Fatalf("%d helpers were noted, want the one of the offered command", len(started))
	}
	if agyRuntimeIsLive(t, started[0]) {
		t.Fatalf("the helper (%d) outlived the cleanup of its test", started[0].PID)
	}
}

// offeredCommand returns the words of the command that the model call of a chat
// asks the chat to run.
func offeredCommand(t *testing.T, out string) []string {
	t.Helper()
	var reply struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil || len(reply.InjectSteps) != 1 {
		t.Fatalf("the model call wrote %q (%v)", out, err)
	}
	text := reply.InjectSteps[0].SystemMessage.SystemMessage
	const lead, tail = "outside the terminal sandbox: ", " If agy asks the user"
	i, j := strings.Index(text, lead), strings.Index(text, tail)
	if i < 0 || j < i {
		t.Fatalf("the text names no command: %s", text)
	}
	return shellWords(t, text[i+len(lead):j])
}

// startByHand loses the chat's offer (it was used up or ran out: a refusal, a slow
// answer), makes another model call, which says nothing but leaves a new offer,
// and starts the helper with the same command by hand. With the helper running,
// the chat is offered nothing.
func startByHand(t *testing.T, w *agyWorld, a *fakeAgy, address string, words []string) {
	t.Helper()
	records, err := filepath.Glob(filepath.Join(w.state, "listen-records", "*.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("the offer records are %v (%v)", records, err)
	}
	if err := os.Remove(records[0]); err != nil {
		t.Fatal(err)
	}
	if later := w.hookOutput(t, a); strings.Contains(later, "agy-listen") {
		t.Fatalf("a chat that was asked once was asked again: %s", later)
	}
	started := w.runStart(t, a, w.shellEnv(a, address, agyToken), words...)
	if started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("the command of the hook did not start the helper after a lost offer: %+v", started)
	}
	if again := w.hookOutput(t, a); strings.Contains(again, "agy-listen") {
		t.Fatalf("a chat with a helper was offered one: %s", again)
	}
}

func TestBinaryAgyListenNeedsAClientProcessAboveIt(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	exe := copyAsAgy(t)
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, exe)
	// The same command run by a program that has no agy above it, as a forged call
	// from outside the chat, is refused and does not use the offer up.
	cmd := exec.CommandContext(ctx, w.zalki("agy-listen", "--start")[0], w.zalki("agy-listen", "--start")[1:]...)
	cmd.Env = w.shellEnv(a, address, agyToken)
	out, err := cmd.Output()
	if err == nil || string(out) != agyFailedLine+" "+agyReasonNoOwner+"\n" {
		t.Fatalf("a start without a client process above it: %q, %v", out, err)
	}
	if started := w.start(t, a, w.shellEnv(a, address, agyToken)); started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("the offer did not survive: %+v", started)
	}
}

func TestBinaryAgyListenRefusesAHelperWithoutAStartAndAChatWithoutAnOffer(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	exe := copyAsAgy(t)
	address := filepath.Join(t.TempDir(), "ls")
	// Register the chat before its first PreInvocation hook can offer the helper.
	a := startFakeAgy(ctx, t, exe)
	w.hook(t, a, "SessionStart", agyTestChat)
	if r := w.start(t, a, w.shellEnv(a, address, agyToken)); r.Code != 1 || r.Out != agyFailedLine+" "+agyReasonNoOffer+"\n" {
		t.Fatalf("a start without an offer: %+v", r)
	}
	// The helper form is not a command to run by hand: it has no pipe of its own.
	serve := a.run(t, w.shellEnv(a, address, agyToken), "", w.zalki("agy-listen", "--serve")...)
	if serve.Code == 0 || strings.Contains(serve.Out, agyToken) || strings.Contains(serve.Out, address) {
		t.Fatalf("--serve run by hand: %+v", serve)
	}
}

func TestReadAgyEnvNeedsEveryVariable(t *testing.T) {
	full := map[string]string{envConversation: "c-1", envAddress: "a", envCSRF: "t", envAgentAPIExe: "/x"}
	lookup := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if env, ok := readAgyEnv(lookup(full)); !ok || env.conversationID != "c-1" {
		t.Fatalf("a full environment: %+v %v", env, ok)
	}
	for name := range full {
		partial := map[string]string{}
		for k, v := range full {
			if k != name {
				partial[k] = v
			}
		}
		if _, ok := readAgyEnv(lookup(partial)); ok {
			t.Fatalf("an environment without %s was accepted", name)
		}
	}
	for _, id := range []string{"a\nb", strings.Repeat("x", 257)} {
		bad := map[string]string{envConversation: id, envAddress: "a", envCSRF: "t", envAgentAPIExe: "/x"}
		if _, ok := readAgyEnv(lookup(bad)); ok {
			t.Fatalf("conversation id %q was accepted", id)
		}
	}
}

func TestCheckAgyExeAcceptsOnlyTheClientsOwnFile(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "agy")
	other := filepath.Join(dir, "other")
	for _, path := range []string{own, other} {
		if err := os.WriteFile(path, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(own, link); err != nil {
		t.Fatal(err)
	}
	resolved, _ := filepath.EvalSymlinks(own)
	clientIs := func(path string) func() (string, error) { return func() (string, error) { return path, nil } }
	if got, err := checkAgyExe(own, clientIs(resolved)); err != nil || got != resolved {
		t.Fatalf("the client's own file: %q %v", got, err)
	}
	if got, err := checkAgyExe(link, clientIs(resolved)); err != nil || got != resolved {
		t.Fatalf("a link to the client's own file must give the real path: %q %v", got, err)
	}
	for name, run := range map[string]func() (string, error){
		"another file":        func() (string, error) { return checkAgyExe(other, clientIs(resolved)) },
		"a relative path":     func() (string, error) { return checkAgyExe("agy", clientIs(resolved)) },
		"a folder":            func() (string, error) { return checkAgyExe(dir, clientIs(dir)) },
		"a missing file":      func() (string, error) { return checkAgyExe(filepath.Join(dir, "none"), clientIs(resolved)) },
		"an unknown client":   func() (string, error) { return checkAgyExe(own, func() (string, error) { return "", os.ErrNotExist }) },
		"a client of no path": func() (string, error) { return checkAgyExe(own, clientIs("")) },
	} {
		if got, err := run(); err == nil {
			t.Fatalf("%s was accepted: %q", name, got)
		}
	}
}

// A relative path is refused even when it names the right file from the current
// folder: the helper never trusts a path that depends on where it runs.
func TestCheckAgyExeRefusesARelativePathThatResolvesHere(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "agy")
	if err := os.WriteFile(exe, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	if got, err := checkAgyExe("agy", func() (string, error) { return resolved, nil }); err == nil {
		t.Fatalf("a relative path was accepted as %q", got)
	}
	if got, err := checkAgyExe(exe, func() (string, error) { return resolved, nil }); err != nil || got != resolved {
		t.Fatalf("the same file by its absolute path: %q %v", got, err)
	}
}

func TestAgyFixedReasonNeverCarriesRawText(t *testing.T) {
	if got := agyFixedReason(&agent.StopError{Reason: "Antigravity has quit"}); got != "Antigravity has quit" {
		t.Fatalf("a known reason: %q", got)
	}
	for _, err := range []error{
		&agent.StopError{Reason: "dial tcp 127.0.0.1:1: refused " + agyToken},
		os.ErrNotExist, model.NewError(model.CodeInternal, "path /private/x"),
	} {
		if got := agyFixedReason(err); got != agyReasonCannot {
			t.Fatalf("an unknown error gave %q", got)
		}
	}
	if got := agyFixedReason(model.NewError(model.CodeConflict, "x")); got != agyReasonHasHelper {
		t.Fatalf("conflict: %q", got)
	}
	if got := agyFixedReason(model.NewError(model.CodeUnauthorized, "x")); got != agyReasonNoOffer {
		t.Fatalf("unauthorized: %q", got)
	}
}

func TestAgyStartAnswerBelievesOnlyTheKnownLines(t *testing.T) {
	for _, test := range []struct {
		name, line string
		err        error
		ready      bool
		reason     string
	}{
		{"armed", "armed\n", nil, true, ""},
		{"armed with spaces", "  armed \n", nil, true, ""},
		{"a known failure", "failed " + agyReasonExe + "\n", nil, false, agyReasonExe},
		{"a failure with its own text", "failed dial tcp 127.0.0.1:1 token-123\n", nil, false, agyReasonCannot},
		{"no line, the pipe timed out", "", os.ErrDeadlineExceeded, false, agyReasonTooLate},
		{"no line and no error", "", nil, false, agyReasonCannot},
		{"a line that is neither", "armed-ish\n", nil, false, agyReasonCannot},
		{"a partial line before an error", "armed", os.ErrDeadlineExceeded, true, ""},
		{"garbage before an error", "x", os.ErrDeadlineExceeded, false, agyReasonCannot},
	} {
		ready, reason := agyStartAnswer(test.line, test.err)
		if ready != test.ready || reason != test.reason {
			t.Fatalf("%s: ready %v reason %q, want %v %q", test.name, ready, reason, test.ready, test.reason)
		}
	}
}

// The helper form run by hand, with the exact pinned command line, is refused
// cleanly when its output is not a pipe (a terminal, a file, a null device), and
// when it is a pipe it still has to pass every check of --start: here the chat's
// variables are missing. No crash of the runtime, no helper.
func TestBinaryAgyServeByHandIsRefusedCleanly(t *testing.T) {
	w := newAgyWorld(t)
	for _, name := range []string{"output to a file", "output to the null device", "output to a pipe"} {
		cmd := exec.CommandContext(t.Context(), w.binary, append(w.pinned, "agy-listen", "--serve")...)
		cmd.Env = []string{"HOME=" + w.home, "PATH=" + os.Getenv("PATH")}
		var out strings.Builder
		switch name {
		case "output to a file":
			file, err := os.Create(filepath.Join(t.TempDir(), "out"))
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			cmd.Stdout, cmd.Stderr = file, &out
		case "output to the null device":
			cmd.Stdout, cmd.Stderr = nil, &out
		default:
			cmd.Stdout, cmd.Stderr = &out, &out
		}
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(out.String(), "fatal error") {
			t.Fatalf("%s: exit %v, output %q", name, err, out.String())
		}
		if name != "output to a pipe" && !strings.Contains(out.String(), "agy-listen --start") {
			t.Fatalf("%s: no hint that --start starts the helper: %q", name, out.String())
		}
		if name == "output to a pipe" && !strings.Contains(out.String(), "failed "+agyReasonNoChat) {
			t.Fatalf("%s: the checks of --start did not run: %q", name, out.String())
		}
		if helperPID(t, w.state) != 0 {
			t.Fatalf("%s: a helper was started", name)
		}
	}
}

// Another user's program is refused by the ownership check alone: the fixture
// presents a system file that the client is said to run, so every other check
// passes.
func TestCheckAgyExeRefusesAProgramOfAnotherUser(t *testing.T) {
	system, err := filepath.EvalSymlinks("/bin/sh")
	if err != nil {
		t.Skip("no /bin/sh")
	}
	info, err := os.Stat(system)
	if err != nil || platform.OwnedByUser(info) {
		t.Skip("the system shell belongs to this user")
	}
	if got, err := checkAgyExe(system, func() (string, error) { return system, nil }); err == nil {
		t.Fatalf("a program of another user was accepted as %q", got)
	}
}

// The helper gets its home folder and the four variables of the chat and nothing
// else, whatever this process has.
func TestTheHelperEnvironmentIsExactlyHomeAndTheChatVariables(t *testing.T) {
	t.Setenv("ZALKI_CAPABILITY", "secret")
	t.Setenv("ANTHROPIC_API_KEY", "secret")
	got := agyHelperEnv("/home/x", agyEnv{conversationID: "c", address: "a", csrf: "t", exe: "/e"})
	want := []string{"HOME=/home/x", "ANTIGRAVITY_CONVERSATION_ID=c", "ANTIGRAVITY_LS_ADDRESS=a", "ANTIGRAVITY_CSRF_TOKEN=t", "ANTIGRAVITY_AGENTAPI_EXE=/e"}
	if !slices.Equal(got, want) {
		t.Fatalf("helper environment %q, want %q", got, want)
	}
}

// startFixtureHelper starts a shell as the helper of --start: it has the write end
// of a pipe as its standard output, in a session of its own.
func startFixtureHelper(t *testing.T, script string) (*os.File, *exec.Cmd) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.CommandContext(context.WithoutCancel(t.Context()), "sh", "-c", script)
	helper.Stdout = write
	platform.DetachChild(helper)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	_ = write.Close()
	// A helper that is killed must be reaped, or it stays as a zombie that still
	// answers a signal 0. A ready one is released by the code under test instead.
	if !strings.Contains(script, "armed") {
		go func() { _ = helper.Wait() }()
	}
	t.Cleanup(func() { _ = platform.KillGroup(helper.Process.Pid); _ = read.Close() })
	return read, helper
}

// A helper that does not report "armed" in time, or reports a failure or
// something else, is killed with its group; one that is armed is let go.
func TestAHelperThatIsNotReadyIsKilledAndOneThatIsReadyIsNot(t *testing.T) {
	for _, test := range []struct {
		name, script, reason string
		ready                bool
	}{
		{"silent", "sleep 60", agyReasonTooLate, false},
		{"a known failure", "echo 'failed " + agyReasonNoOwner + "' ; sleep 60", agyReasonNoOwner, false},
		{"another line", "echo 'something else' ; sleep 60", agyReasonCannot, false},
		{"armed", "echo armed ; sleep 60", "", true},
	} {
		read, helper := startFixtureHelper(t, test.script)
		ready, reason := finishAgyStart(read, helper, 300*time.Millisecond)
		if ready != test.ready || reason != test.reason {
			t.Fatalf("%s: ready %v reason %q, want %v %q", test.name, ready, reason, test.ready, test.reason)
		}
		if gone := processGoneWithin(helper.Process.Pid, time.Second); gone == test.ready {
			t.Fatalf("%s: the helper is gone %v, want gone %v", test.name, gone, !test.ready)
		}
	}
}

// The helper reports once, and then points its output at the null device.
func TestTheHelperReportsOnceAndThenSilencesItsOutput(t *testing.T) {
	var out strings.Builder
	silenced := 0
	report := newAgyReporter(&out, func() error {
		if out.String() != "armed\n" {
			t.Fatalf("the output was silenced before the report: %q", out.String())
		}
		silenced++
		return nil
	})
	report("armed")
	report("failed something")
	if out.String() != "armed\n" || silenced != 1 {
		t.Fatalf("output %q, silenced %d times", out.String(), silenced)
	}
}

// The helper that --start launches carries the minimal environment, not the
// environment of the chat's shell: that holds the keys of other tools. The test
// reads the names only and never prints a value.
func TestTheLaunchedHelperCarriesOnlyTheMinimalEnvironment(t *testing.T) {
	t.Setenv("HOME", "/home/x")
	t.Setenv("ANTHROPIC_API_KEY", "sentinel-api-key")
	t.Setenv("ZALKI_CAPABILITY", "sentinel-capability")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "sentinel-aws")
	w := newAgyWorld(t)
	opts := &commandOptions{snapshot: &config.Snapshot{Paths: config.Paths{
		ConfigFile: config.Value[string]{Value: w.config}, StateDir: config.Value[string]{Value: w.state},
	}}}
	chat := agyEnv{conversationID: "c", address: "a", csrf: "t", exe: "/e"}
	helper := agyHelperCommand(t.Context(), opts, "/bin/zalki", chat)
	names := make([]string, 0, len(helper.Env))
	for _, entry := range helper.Env {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	want := []string{"HOME", envConversation, envAddress, envCSRF, envAgentAPIExe}
	if !slices.Equal(names, want) {
		t.Fatalf("the helper has the environment variables %v, want %v", names, want)
	}
	if !slices.Equal(helper.Args[1:], agyCommand(opts, "--serve")) || helper.Dir != "/" {
		t.Fatalf("the helper command is %q in %q", helper.Args, helper.Dir)
	}
	if helper.SysProcAttr == nil || !helper.SysProcAttr.Setsid {
		t.Fatal("the helper is not started in a session of its own")
	}
}

// The helper outlives the command that starts it: ending the start command's
// context must not end the helper. The stand-in program only waits.
func TestTheLaunchedHelperDoesNotEndWithTheContextOfTheStartCommand(t *testing.T) {
	w := newAgyWorld(t)
	opts := &commandOptions{snapshot: &config.Snapshot{Paths: config.Paths{
		ConfigFile: config.Value[string]{Value: w.config}, StateDir: config.Value[string]{Value: w.state},
	}}}
	waiter := filepath.Join(t.TempDir(), "waiter")
	if err := os.WriteFile(waiter, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	helper := agyHelperCommand(ctx, opts, waiter, agyEnv{conversationID: "c", address: "a", csrf: "t", exe: "/e"})
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- helper.Wait() }()
	t.Cleanup(func() {
		_ = unix.Kill(-helper.Process.Pid, unix.SIGKILL)
		<-ended
	})
	cancel()
	// A helper that follows its context is killed within milliseconds.
	select {
	case err := <-ended:
		ended <- err
		t.Fatalf("the helper ended with the context of the start command: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

// A chat that is opened again in a new agy process is offered the helper once
// more at its first model call, with the same command; a second model call in
// that process says nothing. A second agy that runs the same conversation while
// the first one lives does not move the chat and is offered nothing.
func TestBinaryAChatOpenedAgainInANewAgyProcessIsOfferedTheHelperAgain(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	first := startFakeAgy(ctx, t, copyAsAgy(t))
	w.hook(t, first, "SessionStart", agyTestChat)
	words := offeredCommand(t, w.hookOutput(t, first))
	if again := w.hookOutput(t, first); strings.Contains(again, "agy-listen") {
		t.Fatalf("the first process offered twice: %s", again)
	}
	first.stop(t)

	second := startFakeAgy(ctx, t, copyAsAgy(t))
	reopened := offeredCommand(t, w.hookOutput(t, second))
	if strings.Join(reopened, " ") != strings.Join(words, " ") {
		t.Fatalf("the reopened chat was offered %q, want %q", reopened, words)
	}
	if again := w.hookOutput(t, second); strings.Contains(again, "agy-listen") {
		t.Fatalf("the new process offered twice: %s", again)
	}

	third := startFakeAgy(ctx, t, copyAsAgy(t))
	if other := w.hookOutput(t, third); strings.Contains(other, "agy-listen") {
		t.Fatalf("a second live agy was offered the helper for the same chat: %s", other)
	}
	third.stop(t)
	second.stop(t)
}
