package ownergate

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/zalkilabs/zalki/internal/pluginui"
)

// methodTerminal is the label of an answer typed at the terminal; it goes into the record.
const methodTerminal = "terminal"

const (
	defaultTTY     = "/dev/tty"
	defaultTimeout = 5 * time.Minute
)

// agentMarkers are variables that only an agent chat or its shell sets. Only
// their names are read, and only to see whether they are set. This is a
// convention that stops mistakes; a program that runs as the same user can
// clear them.
var agentMarkers = []string{"ZALKI_ACTOR", "ZALKI_CAPABILITY", "CLAUDECODE", "CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID"}

// Terminal asks at the terminal. The zero value uses the standard streams and
// the controlling terminal. The command's input and output must both be
// terminals, and the key comes from the controlling terminal and never from
// the input, so a pipe cannot answer. Only y or Y is a yes.
type Terminal struct {
	// In and Out are the command's streams; nil means the standard ones.
	In, Out *os.File
	// TTY is the path of the controlling terminal; empty means /dev/tty.
	TTY string
	// Timeout is how long to wait for the key; zero means five minutes.
	Timeout time.Duration
	// Lookup reads a variable; nil means os.LookupEnv.
	Lookup func(name string) (string, bool)
}

// Confirm shows the screen and the question and reads one key.
func (t Terminal) Confirm(ctx context.Context, r Request) (string, error) {
	if inAgentChat(t) {
		return "", ErrAgentChat
	}
	tty, err := openTerminal(t)
	if err != nil {
		return "", err
	}
	defer tty.Close() //nolint:errcheck // Nothing was written to it.
	restore, err := pluginui.RawTerminal(tty)
	if err != nil {
		return "", ErrNoTerminal
	}
	defer restore()
	for _, line := range r.Screen {
		if _, err := fmt.Fprintln(tty, line); err != nil {
			return "", ErrNoTerminal
		}
	}
	if _, err := fmt.Fprint(tty, r.Question+" "); err != nil {
		return "", ErrNoTerminal
	}
	// Keys typed before the question is shown are not an answer to it.
	if err := pluginui.FlushInput(tty); err != nil {
		return "", ErrNoTerminal
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	answer := readKey(ctx, tty, timeout)
	if answer != 'y' && answer != 'Y' {
		_, _ = fmt.Fprintln(tty, "n")
		return "", ErrDeclined
	}
	_, _ = fmt.Fprintln(tty, "y")
	return methodTerminal, nil
}

// inAgentChat is true when a variable of an agent chat is set to something.
func inAgentChat(t Terminal) bool {
	lookup := t.Lookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	for _, name := range agentMarkers {
		if value, ok := lookup(name); ok && value != "" {
			return true
		}
	}
	return false
}

// openTerminal checks that the command's input and output are terminals and opens the
// controlling terminal, where the question is shown and the key is read. The caller closes it.
func openTerminal(t Terminal) (tty *os.File, err error) {
	in, out := t.In, t.Out
	if in == nil {
		in = os.Stdin
	}
	if out == nil {
		out = os.Stdout
	}
	if !pluginui.IsTerminal(in) || !pluginui.IsTerminal(out) {
		return nil, ErrNoTerminal
	}
	path := t.TTY
	if path == "" {
		path = defaultTTY
	}
	tty, err = os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // G304: the path is the controlling terminal or a test terminal.
	if err != nil {
		return nil, ErrNoTerminal
	}
	return tty, nil
}

// readKey returns the first byte typed, or zero when the time ends, the
// context is done or the read fails. A read that is still waiting then is
// left behind; the command ends right after.
func readKey(ctx context.Context, tty *os.File, timeout time.Duration) byte {
	keys := make(chan byte, 1)
	go func() {
		var one [1]byte
		if n, err := tty.Read(one[:]); n == 1 && err == nil {
			keys <- one[0]
			return
		}
		keys <- 0
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case key := <-keys:
		return key
	case <-timer.C:
	case <-ctx.Done():
	}
	return 0
}
