package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/zalkilabs/zalki/internal/bus"
)

// The test binary plays the Antigravity command, as the Antigravity test of the
// MCP server does: a copy of it named agy is the client process of a chat, runs
// the commands that the test sends it (the hooks and the helper of the chat) and
// answers the agentapi calls of the helper.
const agyRoleEnv = "ZALKI_AGY_ROLE"

// runAgyTestRole runs one of the roles of the test binary. It reports whether
// this process was started for a role.
func runAgyTestRole() (code int, handled bool) {
	if os.Getenv(agyRoleEnv) == "client" {
		return runFakeAgyClient(), true
	}
	if len(os.Args) > 2 && os.Args[1] == "agentapi" && filepath.Base(os.Args[0]) == "agy" {
		return runFakeAgentAPI(), true
	}
	return 0, false
}

// agyCommandLine is one line the test sends to the client process.
type agyCommandLine struct {
	Argv  []string `json:"argv"`
	Stdin string   `json:"stdin"`
	Env   []string `json:"env"`
}

type agyCommandResult struct {
	Code int    `json:"code"`
	Out  string `json:"out"`
}

func runFakeAgyClient() int {
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(make([]byte, 1<<20), 1<<20)
	for lines.Scan() {
		var line agyCommandLine
		if json.Unmarshal(lines.Bytes(), &line) != nil || len(line.Argv) == 0 {
			return 2
		}
		cmd := exec.CommandContext(context.Background(), line.Argv[0], line.Argv[1:]...)
		cmd.Env = line.Env
		cmd.Stdin = strings.NewReader(line.Stdin)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		code := 0
		if err := cmd.Run(); err != nil {
			code = 1
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
		}
		raw, _ := json.Marshal(agyCommandResult{Code: code, Out: out.String()})
		fmt.Println(string(raw))
	}
	return 0
}

// runFakeAgentAPI answers "agentapi ...". The test passes a file prefix as the
// server address: the call log and the wanted answer live in files next to it.
func runFakeAgentAPI() int {
	address, token := os.Getenv("ANTIGRAVITY_LS_ADDRESS"), os.Getenv("ANTIGRAVITY_CSRF_TOKEN")
	names := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	sort.Strings(names)
	record, _ := json.Marshal(map[string]any{"args": os.Args[2:], "env": names})
	if file, err := os.OpenFile(address+".calls", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = file.Write(append(record, '\n'))
		_ = file.Close()
	}
	// The real client prints its own address and token when it fails.
	fmt.Println("server", address, token)
	if token == "" {
		fmt.Fprintln(os.Stderr, "missing CSRF token", address, token)
		return 1
	}
	mode, _ := os.ReadFile(address + ".mode")
	switch strings.TrimSpace(string(mode)) {
	case "refused":
		fmt.Fprintln(os.Stderr, "dial tcp "+address+": connect: connection refused", token)
		return 1
	case "sandbox":
		fmt.Fprintln(os.Stderr, "operation not permitted", address, token)
		return 1
	case "slow":
		time.Sleep(30 * time.Second)
	}
	return 0
}

// fakeAgy is a client process of a chat.
type fakeAgy struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out *bufio.Reader
	exe string
}

// copyAsAgy copies this test binary to a file named agy.
func copyAsAgy(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	path := filepath.Join(t.TempDir(), "agy")
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func startFakeAgy(ctx context.Context, t *testing.T, exe string) *fakeAgy {
	t.Helper()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Env = []string{agyRoleEnv + "=client", "PATH=" + os.Getenv("PATH")}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	a := &fakeAgy{cmd: cmd, in: in, out: bufio.NewReader(out), exe: exe}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return a
}

// run runs one command under the client process, as its tool shell does.
func (a *fakeAgy) run(t *testing.T, env []string, stdin string, argv ...string) agyCommandResult {
	t.Helper()
	line, err := json.Marshal(agyCommandLine{Argv: argv, Stdin: stdin, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.in.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	answer := make(chan string, 1)
	go func() { text, _ := a.out.ReadString('\n'); answer <- text }()
	select {
	case text := <-answer:
		var result agyCommandResult
		if json.Unmarshal([]byte(text), &result) != nil {
			t.Fatalf("the client process answered %q", text)
		}
		return result
	case <-time.After(60 * time.Second):
		t.Fatal("the client process did not answer")
	}
	return agyCommandResult{}
}

// stop ends the client process, as a quit of agy does.
func (a *fakeAgy) stop(t *testing.T) {
	t.Helper()
	_ = a.in.Close()
	if err := a.cmd.Wait(); err != nil {
		t.Fatalf("agy process: %v", err)
	}
}

func agyHookPayload(event, conversation string) string {
	payload := map[string]any{
		"hookEventName": event, "conversationId": conversation, "cwd": "/fixture", "workspacePaths": []string{"/fixture"},
		"transcriptPath": "/fixture/t.jsonl", "artifactDirectoryPath": "/fixture/a", "modelName": "m", "lastUserInput": "hi",
	}
	if event == "PreInvocation" {
		payload["invocationNum"], payload["initialNumSteps"] = 0, 0
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

// agyWorld is a state folder, a config file and the zalki binary.
type agyWorld struct {
	binary, config, state, home string
	pinned                      []string
	helpers                     []bus.RuntimeInfo // every helper that was started, with its start time
}

func newAgyWorld(t *testing.T) *agyWorld {
	t.Helper()
	return newAgyWorldIn(t, t.TempDir())
}

func newAgyWorldIn(t *testing.T, dir string) *agyWorld {
	t.Helper()
	w := &agyWorld{binary: checkRealBinary(t), config: filepath.Join(dir, "config.json"), state: filepath.Join(dir, "state"), home: dir}
	w.pinned = []string{"--config", w.config, "--state", w.state}
	// A helper ends up to two seconds after its client process, and it writes to the
	// state folder as it ends: its runtime record is removed first, and its last
	// log line comes after that. Cleanups run in reverse order: this one runs after
	// the client processes have ended and before any folder of the test is removed.
	t.Cleanup(func() { w.waitForHelpersToEnd(t) })
	return w
}

// noteHelpers records the helpers that the state names now. A helper that is
// recorded is waited for even after it has removed its runtime record.
func (w *agyWorld) noteHelpers() {
	for _, row := range helperRows(w.state) {
		if row.Process == nil {
			continue
		}
		known := false
		for _, have := range w.helpers {
			known = known || have.Process.PID == row.Process.PID && have.Process.Start == row.Process.Start
		}
		if !known {
			w.helpers = append(w.helpers, row)
		}
	}
}

// waitForHelpersToEnd waits for every helper that this world started or that its
// state names. A process id that another process took over does not count.
func (w *agyWorld) waitForHelpersToEnd(t *testing.T) {
	t.Helper()
	w.noteHelpers()
	for _, row := range w.helpers {
		for deadline := time.Now().Add(12 * time.Second); agyRuntimeIsLive(t, row); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Errorf("the helper (%d) did not end with its client process", row.PID)
				break
			}
		}
	}
}

// runStart runs a start command under the client process and notes the helper
// that it started.
func (w *agyWorld) runStart(t *testing.T, a *fakeAgy, env []string, argv ...string) agyCommandResult {
	t.Helper()
	result := a.run(t, env, "", argv...)
	w.noteHelpers()
	return result
}

// zalki is the command line of a zalki command with the pinned arguments.
func (w *agyWorld) zalki(words ...string) []string {
	return append(append([]string{w.binary}, w.pinned...), words...)
}

func (w *agyWorld) hook(t *testing.T, a *fakeAgy, event, conversation string) {
	t.Helper()
	env := []string{"HOME=" + w.home, "PATH=" + os.Getenv("PATH")}
	if r := a.run(t, env, agyHookPayload(event, conversation), w.zalki("hook", "--agent", "antigravity")...); r.Code != 0 {
		t.Fatalf("hook %s: exit %d: %s", event, r.Code, r.Out)
	}
}

func (w *agyWorld) offer(t *testing.T, a *fakeAgy, conversation string) {
	t.Helper()
	actor := "antigravity:" + conversation
	sum := sha256.Sum256([]byte(actor))
	path := filepath.Join(w.state, "listen-records", hex.EncodeToString(sum[:16])+".json")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the first model call must create a fresh offer: %v", err)
	}
	started := time.Now()
	w.hook(t, a, "PreInvocation", conversation)
	w.hook(t, a, "Stop", conversation)
	requireAgyHookOffer(t, w, conversation, path, started)
}

func requireAgyHookOffer(t *testing.T, w *agyWorld, conversation, path string, started time.Time) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var offer struct {
		Actor      string `json:"actor"`
		Generation string `json:"generation"`
		OwnerPID   int    `json:"owner_pid"`
		OwnerStart string `json:"owner_start"`
		SecretHash string `json:"secret_hash"`
		ExpiresAt  string `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &offer); err != nil {
		t.Fatal(err)
	}
	current := sessionOf(t, w.state, conversation)
	expiry, err := time.Parse(time.RFC3339Nano, offer.ExpiresAt)
	if err != nil || !expiry.After(started) || current.Owner == nil || offer.Actor != current.ID || offer.Generation != current.Generation || offer.OwnerPID != current.Owner.PID || offer.OwnerStart != current.Owner.Start || offer.SecretHash != "" {
		t.Fatal("the real model-call hook did not write the exact current uncoded offer")
	}
}

// shellEnv is the environment of the chat's tool shell.
func (w *agyWorld) shellEnv(a *fakeAgy, address, token string) []string {
	return []string{
		"HOME=" + w.home, "PATH=" + os.Getenv("PATH"),
		"ANTIGRAVITY_CONVERSATION_ID=" + agyTestChat, "ANTIGRAVITY_LS_ADDRESS=" + address, "ANTIGRAVITY_CSRF_TOKEN=" + token, "ANTIGRAVITY_AGENTAPI_EXE=" + a.exe,
	}
}

func (w *agyWorld) start(t *testing.T, a *fakeAgy, env []string, extra ...string) agyCommandResult {
	t.Helper()
	return w.runStart(t, a, env, w.zalki(append([]string{"agy-listen", "--start"}, extra...)...)...)
}

func callsOf(t *testing.T, address string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(address + ".calls")
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var call map[string]any
		if json.Unmarshal([]byte(line), &call) != nil {
			t.Fatalf("a call line %q", line)
		}
		calls = append(calls, call)
	}
	return calls
}

// wakeCallsOf counts the send-message calls.
func wakeCallsOf(t *testing.T, address string) int {
	t.Helper()
	count := 0
	for _, call := range callsOf(t, address) {
		if args, _ := call["args"].([]any); len(args) > 0 && args[0] == "send-message" {
			count++
		}
	}
	return count
}

func processGoneWithin(pid int, limit time.Duration) bool {
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			return true
		}
	}
	return false
}

// hookOutput runs the model-call hook of the test chat and returns what it wrote
// to the client.
func (w *agyWorld) hookOutput(t *testing.T, a *fakeAgy) string {
	t.Helper()
	env := []string{"HOME=" + w.home, "PATH=" + os.Getenv("PATH")}
	r := a.run(t, env, agyHookPayload("PreInvocation", agyTestChat), w.zalki("hook", "--agent", "antigravity")...)
	if r.Code != 0 {
		t.Fatalf("the model-call hook: exit %d: %s", r.Code, r.Out)
	}
	return r.Out
}

// shellWords splits a command that was quoted by clientconfig.ShellQuote: each
// word in single quotes, a single quote inside a word as '"'"'.
func shellWords(t *testing.T, command string) []string {
	t.Helper()
	var words []string
	for rest := strings.TrimSpace(command); rest != ""; {
		var word strings.Builder
		for strings.HasPrefix(rest, "'") || strings.HasPrefix(rest, `"'"`) {
			if strings.HasPrefix(rest, `"'"`) {
				word.WriteByte('\'')
				rest = rest[3:]
				continue
			}
			end := strings.Index(rest[1:], "'")
			if end < 0 {
				t.Fatalf("unterminated quote in %q", command)
			}
			word.WriteString(rest[1 : 1+end])
			rest = rest[end+2:]
		}
		words = append(words, word.String())
		rest = strings.TrimLeft(rest, " ")
	}
	return words
}
