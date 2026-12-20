package ownergate

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var _ Gate = Terminal{}

// ptyEnd is a pseudo-terminal: slave is what the command sees as its terminal,
// and keys typed on master are what the person types.
type ptyEnd struct {
	master, slave *os.File
	path          string
	mu            sync.Mutex
	seen          bytes.Buffer
}

func newPTY(t *testing.T) *ptyEnd {
	t.Helper()
	master, path, err := openTestPTY()
	if err != nil {
		t.Skipf("no pseudo-terminal here: %v", err)
	}
	slave, err := os.OpenFile(path, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		t.Fatal(err)
	}
	p := &ptyEnd{master: master, slave: slave, path: path}
	t.Cleanup(func() { _ = slave.Close(); _ = master.Close() })
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			p.mu.Lock()
			p.seen.Write(chunk[:n])
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return p
}

func (p *ptyEnd) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen.String()
}

func (p *ptyEnd) waitForQuestion(t *testing.T) {
	t.Helper()
	for range 400 {
		if strings.Contains(p.output(), "[y/N]") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never saw the question in %q", p.output())
}

func (p *ptyEnd) typeKeys(t *testing.T, keys string) {
	t.Helper()
	if _, err := p.master.WriteString(keys); err != nil {
		t.Fatal(err)
	}
}

type answer struct {
	method string
	err    error
}

func (p *ptyEnd) confirm(ctx context.Context, term Terminal, r Request) <-chan answer {
	done := make(chan answer, 1)
	go func() {
		method, err := term.Confirm(ctx, r)
		done <- answer{method, err}
	}()
	return done
}

func noMarkers(string) (string, bool) { return "", false }

func request() Request {
	return Request{Screen: []string{"Chat  codex:one  Codex"}, Question: "Give the name x to this chat? [y/N]", Reason: "x"}
}

func (p *ptyEnd) terminal() Terminal {
	return Terminal{In: p.slave, Out: p.slave, TTY: p.path, Timeout: 5 * time.Second, Lookup: noMarkers}
}

// answer types the keys again and again until Confirm returns. Keys typed before
// the question is ready are thrown away, as they should be, so one try is not enough.
func (p *ptyEnd) answer(t *testing.T, done <-chan answer, keys string) answer {
	t.Helper()
	for range 200 {
		p.typeKeys(t, keys)
		select {
		case a := <-done:
			return a
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("Confirm did not return")
	return answer{}
}

func result(t *testing.T, done <-chan answer) answer {
	t.Helper()
	select {
	case a := <-done:
		return a
	case <-time.After(10 * time.Second):
		t.Fatal("Confirm did not return")
		return answer{}
	}
}

func TestYesAnswersFromTheTerminal(t *testing.T) {
	for _, key := range []string{"y", "Y"} {
		p := newPTY(t)
		done := p.confirm(t.Context(), p.terminal(), request())
		p.waitForQuestion(t)
		got := p.answer(t, done, key)
		if got.err != nil || got.method != "terminal" {
			t.Fatalf("key %q: %+v", key, got)
		}
		if out := p.output(); !strings.Contains(out, "Chat  codex:one  Codex") || !strings.Contains(out, "Give the name x to this chat? [y/N] ") {
			t.Fatalf("screen = %q", out)
		}
	}
}

func TestAnythingButYIsNo(t *testing.T) {
	for _, key := range []string{"n", "N", "\r", "\n", "x", " ", "q", "\x03", "\x04", "\x1b"} {
		p := newPTY(t)
		done := p.confirm(t.Context(), p.terminal(), request())
		p.waitForQuestion(t)
		got := p.answer(t, done, key)
		if got.err != ErrDeclined || got.method != "" { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("key %q: %+v", key, got)
		}
	}
}

func TestNoAnswerInTimeIsNo(t *testing.T) {
	p := newPTY(t)
	term := p.terminal()
	term.Timeout = 50 * time.Millisecond
	got := result(t, p.confirm(t.Context(), term, request()))
	if got.err != ErrDeclined { //nolint:errorlint // The gate returns the value itself.
		t.Fatalf("got %+v", got)
	}
}

func TestACancelledCommandIsNo(t *testing.T) {
	p := newPTY(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := p.confirm(ctx, p.terminal(), request())
	p.waitForQuestion(t)
	cancel()
	if got := result(t, done); got.err != ErrDeclined { //nolint:errorlint // The gate returns the value itself.
		t.Fatalf("got %+v", got)
	}
}

func TestTheTerminalModeComesBack(t *testing.T) {
	p := newPTY(t)
	before, err := unix.IoctlGetTermios(int(p.slave.Fd()), termiosGet)
	if err != nil {
		t.Fatal(err)
	}
	done := p.confirm(t.Context(), p.terminal(), request())
	p.waitForQuestion(t)
	p.answer(t, done, "n")
	after, err := unix.IoctlGetTermios(int(p.slave.Fd()), termiosGet)
	if err != nil || *before != *after {
		t.Fatalf("the terminal mode changed: %v", err)
	}
}

func TestAKeyOnTheCommandInputIsNotAnAnswer(t *testing.T) {
	input, tty := newPTY(t), newPTY(t)
	input.typeKeys(t, "y\n")
	term := Terminal{In: input.slave, Out: input.slave, TTY: tty.path, Timeout: 100 * time.Millisecond, Lookup: noMarkers}
	if got := result(t, input.confirm(t.Context(), term, request())); got.err != ErrDeclined { //nolint:errorlint // The gate returns the value itself.
		t.Fatalf("a y on the input answered: %+v", got)
	}
}

// Keys typed before the question is shown are not an answer to it.
func TestKeysTypedBeforeTheQuestionAreNotAnAnswer(t *testing.T) {
	for _, typed := range []string{"y", "Y", "yy\n", "n"} {
		p := newPTY(t)
		p.typeKeys(t, typed)
		time.Sleep(50 * time.Millisecond)
		term := p.terminal()
		term.Timeout = 300 * time.Millisecond
		got := result(t, p.confirm(t.Context(), term, request()))
		if got.err != ErrDeclined || got.method != "" { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("typed %q before the question: %+v", typed, got)
		}
	}
}

// A key typed after the question is an answer, also when other keys came before.
func TestAFreshYAfterOldKeysIsYes(t *testing.T) {
	p := newPTY(t)
	p.typeKeys(t, "nnn")
	time.Sleep(50 * time.Millisecond)
	done := p.confirm(t.Context(), p.terminal(), request())
	p.waitForQuestion(t)
	if got := p.answer(t, done, "y"); got.err != nil || got.method != "terminal" {
		t.Fatalf("got %+v", got)
	}
}

// The screen and the question are shown on the terminal that the key comes from,
// not on the command's output.
func TestTheQuestionIsShownWhereTheKeyIsRead(t *testing.T) {
	tty, output := newPTY(t), newPTY(t)
	term := Terminal{In: output.slave, Out: output.slave, TTY: tty.path, Timeout: 5 * time.Second, Lookup: noMarkers}
	done := tty.confirm(t.Context(), term, request())
	tty.waitForQuestion(t)
	if got := tty.answer(t, done, "y"); got.err != nil {
		t.Fatalf("got %+v", got)
	}
	if out := output.output(); out != "" {
		t.Fatalf("the question was shown on the command output: %q", out)
	}
	if out := tty.output(); !strings.Contains(out, "Chat  codex:one  Codex") {
		t.Fatalf("the screen is missing on the terminal: %q", out)
	}
}

func TestAPipeIsNoTerminal(t *testing.T) {
	p := newPTY(t)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	if _, err := writer.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	for name, term := range map[string]Terminal{
		"input is a pipe":    {In: reader, Out: p.slave, TTY: p.path},
		"output is a pipe":   {In: p.slave, Out: writer, TTY: p.path},
		"no controlling tty": {In: p.slave, Out: p.slave, TTY: "/nonexistent/tty"},
		"tty is a file":      {In: p.slave, Out: p.slave, TTY: os.DevNull},
	} {
		term.Lookup, term.Timeout = noMarkers, 200*time.Millisecond
		if _, err := term.Confirm(t.Context(), request()); err != ErrNoTerminal { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("%s: %v", name, err)
		}
	}
	if out := p.output(); out != "" {
		t.Fatalf("something was printed without a terminal: %q", out)
	}
}

// Nothing is written to a TTY that is an ordinary file.
func TestNothingIsWrittenToATTYThatIsAFile(t *testing.T) {
	p := newPTY(t)
	scratch := filepath.Join(t.TempDir(), "tty")
	if err := os.WriteFile(scratch, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	term := Terminal{In: p.slave, Out: p.slave, TTY: scratch, Lookup: noMarkers, Timeout: 200 * time.Millisecond}
	if _, err := term.Confirm(t.Context(), request()); err != ErrNoTerminal { //nolint:errorlint // The gate returns the value itself.
		t.Fatalf("got %v", err)
	}
	if data, err := os.ReadFile(scratch); err != nil || len(data) != 0 {
		t.Fatalf("the file holds %q, %v", data, err)
	}
}

func TestAgentChatMarkersRefuseBeforeAnythingElse(t *testing.T) {
	p := newPTY(t)
	for _, marker := range agentMarkers {
		term := p.terminal()
		term.Lookup = func(name string) (string, bool) { return "value", name == marker }
		if _, err := term.Confirm(t.Context(), request()); err != ErrAgentChat { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("%s: %v", marker, err)
		}
		// Even with no terminal at all, the chat is named first.
		none := Terminal{In: os.Stdin, Out: os.Stdout, TTY: "/nonexistent/tty", Lookup: term.Lookup}
		if _, err := none.Confirm(t.Context(), request()); err != ErrAgentChat { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("%s without a terminal: %v", marker, err)
		}
		term.Lookup = func(name string) (string, bool) { return "", name == marker }
		done := p.confirm(t.Context(), term, request())
		p.waitForQuestion(t)
		if got := p.answer(t, done, "n"); got.err != ErrDeclined { //nolint:errorlint // The gate returns the value itself.
			t.Fatalf("%s set but empty: %+v", marker, got)
		}
	}
	if len(agentMarkers) < 6 {
		t.Fatalf("markers = %v", agentMarkers)
	}
}

func TestTheRealEnvironmentIsReadByName(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	_, err := Terminal{}.Confirm(t.Context(), request())
	if err != ErrAgentChat { //nolint:errorlint // The gate returns the value itself.
		t.Fatalf("got %v", err)
	}
}

// The list is a convention that the docs describe. A change to it is a deliberate
// change of this test.
func TestTheAgentChatMarkersAreThese(t *testing.T) {
	want := []string{"ZALKI_ACTOR", "ZALKI_CAPABILITY", "CLAUDECODE", "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"}
	if !slices.Equal(agentMarkers, want) {
		t.Fatalf("markers = %v", agentMarkers)
	}
	if defaultTimeout != 5*time.Minute || defaultTTY != "/dev/tty" || methodTerminal != "terminal" {
		t.Fatal("a default of the gate changed")
	}
}
