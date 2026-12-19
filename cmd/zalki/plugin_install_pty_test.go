//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/plugins"
)

// ptyShell is the owner's shell on the terminal: it runs zalki, reports its
// exit code, then reads the next line typed on the terminal and echoes it. The
// INT trap keeps the shell alive when Ctrl-C reaches its process group, as an
// interactive shell would; zalki itself starts with the default action.
const ptyShell = `trap : INT; "$0" "$@"; echo "zalki exited $?"; IFS= read -r line; echo "shell got: $line"`

// stillWaitingWindow is how long a test lets zalki handle a first cancel
// before it checks that zalki still waits at its point of no return.
const stillWaitingWindow = 500 * time.Millisecond

// ptySession runs the real binary under ptyShell on a pseudo-terminal.
type ptySession struct {
	master *os.File
	mu     sync.Mutex
	text   strings.Builder
	more   chan struct{}
}

func (s *ptySession) collect() {
	buf := make([]byte, 4096)
	for {
		n, err := s.master.Read(buf)
		s.mu.Lock()
		s.text.Write(buf[:n])
		s.mu.Unlock()
		select {
		case s.more <- struct{}{}:
		default:
		}
		if err != nil {
			close(s.more)
			return
		}
	}
}

func (s *ptySession) output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// waitFor blocks until the output contains want; it fails after the deadline.
func (s *ptySession) waitFor(t *testing.T, want string, deadline <-chan time.Time) {
	t.Helper()
	for !strings.Contains(s.output(), want) {
		select {
		case _, ok := <-s.more:
			if !ok && !strings.Contains(s.output(), want) {
				t.Fatalf("output ended without %q:\n%s", want, s.output())
			}
		case <-deadline:
			t.Fatalf("no %q in time:\n%s", want, s.output())
		}
	}
}

func (s *ptySession) typeText(t *testing.T, text string) {
	t.Helper()
	if _, err := s.master.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// answer waits for each prompt in turn and types its answer.
func (s *ptySession) answer(t *testing.T, deadline <-chan time.Time, steps ...[2]string) {
	t.Helper()
	for _, step := range steps {
		s.waitFor(t, step[0], deadline)
		s.typeText(t, step[1])
	}
}

// assertExitThenShellGetsInput checks that zalki exits with code within 5 s,
// and that a line typed afterwards reaches the shell, not zalki.
func (s *ptySession) assertExitThenShellGetsInput(t *testing.T, code string) {
	t.Helper()
	s.waitFor(t, "zalki exited "+code, time.After(5*time.Second))
	s.typeText(t, "next command\n")
	s.waitFor(t, "shell got: next command", time.After(5*time.Second))
}

// Ctrl-C on a real terminal must end the install at once and install nothing.
// In line mode (TERM=dumb) the terminal turns it into a real SIGINT; on the
// raw-key question it is a key. Native and Go plugins.
func TestPluginInstallRealTerminalCtrlC(t *testing.T) {
	binary := checkRealBinary(t)
	for _, c := range []struct {
		name, term string
		goTool     bool
		steps      [][2]string
		ctrlCAt    string
	}{
		{"line mode, native, at the question", "dumb", false, nil, "Install it?"},
		{"line mode, go, at the question", "dumb", true, nil, "Install it?"},
		{"raw keys, native", "xterm-256color", false, nil, "Install it?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			store, _ := pluginOwnerFixture(t)
			folder := nativeInstallFolder(t)
			if c.goTool {
				folder = fakeGoFolder(t, `printf built > plugin; chmod 700 plugin`)
			}
			session := startPTYInstall(t, binary, store.Dir(), folder, c.term)
			deadline := time.After(20 * time.Second)
			session.answer(t, deadline, c.steps...)
			session.waitFor(t, c.ctrlCAt, deadline)
			session.typeText(t, "\x03")
			session.waitFor(t, "Cancelled. Nothing was installed.", deadline)
			session.assertExitThenShellGetsInput(t, "0")
			if out := session.output(); strings.Contains(out, "Installed. Start it with:") || strings.Contains(out, "Building...") {
				t.Fatalf("work went on after Ctrl-C:\n%s", out)
			}
			assertNothingInstalled(t, store.Dir())
		})
	}
}

// Ctrl-C while the build runs stops it at once; nothing is left behind.
func TestPluginInstallRealTerminalCtrlCDuringBuild(t *testing.T) {
	binary := checkRealBinary(t)
	store, _ := pluginOwnerFixture(t)
	ready := filepath.Join(t.TempDir(), "build-ready")
	if _, err := os.Lstat(ready); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("build readiness file was not fresh: %v", err)
	}
	script := fmt.Sprintf("set -C\nprintf ready > %s\nexec sleep 30", shellQuote(ready))
	session := startPTYInstall(t, binary, store.Dir(), fakeGoFolder(t, script), "dumb")
	deadline := time.After(20 * time.Second)
	session.answer(t, deadline, [2]string{"Install it?", "y\n"})
	session.waitFor(t, "Building...", deadline)
	// Wait for the build child, not the first start of a child process.
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		body, err := os.ReadFile(ready)
		if err == nil && string(body) == "ready" {
			break
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-deadline:
			t.Fatalf("build child was not ready in time:\n%s", session.output())
		case <-poll.C:
		}
	}
	session.typeText(t, "\x03")
	session.waitFor(t, "Cancelled. Nothing was installed.", deadline)
	session.assertExitThenShellGetsInput(t, "0")
	if strings.Contains(session.output(), "build failed") {
		t.Fatal(session.output())
	}
	assertNothingInstalled(t, store.Dir())
}

// At the point of no return (Commit waits for the Store lock) the first Ctrl-C
// cannot stop the install; the second one ends the process at once.
func TestPluginInstallRealTerminalSecondCtrlCKills(t *testing.T) {
	binary := checkRealBinary(t)
	store, _ := pluginOwnerFixture(t)
	session := startPTYInstall(t, binary, store.Dir(), nativeInstallFolder(t), "dumb")
	deadline := time.After(20 * time.Second)
	session.waitFor(t, "Install it?", deadline)
	lock := holdStoreLock(t, store.Dir())
	defer lock.Close()
	session.typeText(t, "y\n")
	session.waitFor(t, "Enabling...", deadline)
	waitForPin(t, store.Dir(), "demo", deadline)
	session.typeText(t, "\x03")
	// Give zalki time to handle the first Ctrl-C (it restores the default
	// action); it must still be waiting for the lock afterwards, as designed.
	wait := time.After(stillWaitingWindow)
	for waited := false; !waited; {
		select {
		case <-session.more:
		case <-wait:
			waited = true
		}
		if strings.Contains(session.output(), "zalki exited") {
			t.Fatalf("the first Ctrl-C ended the commit wait:\n%s", session.output())
		}
	}
	session.typeText(t, "\x03")
	session.assertExitThenShellGetsInput(t, "130") // 128 + SIGINT: killed by the default action
	if _, err := os.Stat(filepath.Join(store.Dir(), "plugins", "demo.json")); err == nil {
		t.Fatal("a record was written although the lock was held")
	}
}

// pinName is the file name of a pinned artifact: its SHA-256 in hex.
var pinName = regexp.MustCompile(`^[0-9a-f]{64}$`)

// waitForPin waits until Commit has published the pinned artifact at
// <state>/plugins/<name>.bin/<sha256>. Commit does that after the last cancel
// check and before it waits for the Store lock, so from then on a first cancel
// is too late by design. "Enabling..." is printed BEFORE that check, so the
// output line alone is not a safe point for the first cancel.
func waitForPin(t *testing.T, state, name string, deadline <-chan time.Time) {
	t.Helper()
	dir := filepath.Join(state, "plugins", name+".bin")
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		entries, _ := os.ReadDir(dir) // missing until Commit creates it
		for _, entry := range entries {
			if entry.Type().IsRegular() && pinName.MatchString(entry.Name()) {
				return
			}
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatalf("no pinned artifact in %s in time", dir)
		}
	}
}

// holdStoreLock takes the Store's exclusive lock, as another zalki would.
func holdStoreLock(t *testing.T, state string) *os.File {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(state, "lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return file
}

// startPTYInstall starts ptyShell with the real binary on a new pseudo-terminal
// that is the shell's controlling terminal. A pty open error fails the test:
// only a missing ZALKI_TEST_BINARY may skip it. Cleanup always kills the
// session's process group and waits for it, so an early failure leaves no orphan.
func startPTYInstall(t *testing.T, binary, state, folder, term string) *ptySession {
	t.Helper()
	return startPTYPlugin(t, binary, state, term, "install", folder)
}

func startPTYPlugin(t *testing.T, binary, state, term string, args ...string) *ptySession {
	t.Helper()
	return startPTYCommand(t, binary, state, term, append([]string{"plugins"}, args...)...)
}

func startPTYCommand(t *testing.T, binary, state, term string, args ...string) *ptySession {
	t.Helper()
	master, slavePath, err := openTestPTY()
	if err != nil {
		t.Fatal("cannot open a pseudo-terminal:", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"-c", ptyShell, binary, "--state", state, "--log-level", "off"}, args...)
	cmd := exec.CommandContext(context.WithoutCancel(t.Context()), "/bin/sh", argv...)
	cmd.Cancel = nil // Only the exclusive cleanup owner may stop this shell.
	cmd.Env = append(os.Environ(), "TERM="+term, "HOME="+t.TempDir())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	err = cmd.Start()
	_ = slave.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopPTYInstall(t, cmd) })
	session := &ptySession{master: master, more: make(chan struct{}, 1)}
	go session.collect()
	return session
}

// resolvedFolder is the folder as the binary shows it: links resolved.
func resolvedFolder(t *testing.T, folder string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestPluginReviewScreensRealBinary(t *testing.T) {
	binary := checkRealBinary(t)
	for _, term := range []string{"dumb", "xterm-256color"} {
		t.Run(term, func(t *testing.T) {
			t.Run("install", func(t *testing.T) {
				store, _ := pluginOwnerFixture(t)
				folder := nativeInstallFolder(t)
				// The binary prints the folder with its links resolved, whatever the
				// test's temporary folder is (the alias suite makes it a link).
				shown := resolvedFolder(t, folder)
				session := startPTYInstall(t, binary, store.Dir(), folder, term)
				want := fmt.Sprintf(`Preparing...
Install "demo" (local/demo 0.1.0, author's claim) from %s
It runs as you, with no sandbox. It can do anything your user can do; the access below limits only what it can do through Zalki.
Ready-made artifact; runs: ["bin/plugin"]
In Zalki it will:
  see the status of all sessions, now and later
  get messages that sessions send to it, and answer the sender
Install it? [y/N] `, shown)
				assertPTYReviewScreen(t, session, "Install it? [y/N] ", want, term)
				assertNothingInstalled(t, store.Dir())
			})
			t.Run("update", func(t *testing.T) {
				state, folder, old := installedUpdateFolder(t, "demo")
				changeUpdateFolder(t, folder)
				shown := resolvedFolder(t, folder)
				source, err := plugins.SnapshotInstallSource(folder, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				session := startPTYPlugin(t, binary, state, term, "update", "demo")
				want := fmt.Sprintf(`Update "demo" (local/demo 0.1.0, author's claim); keeps identity/data; stays enabled
STATUS: true -> true (scope all sessions, now and later)
RECEIVE: true -> true (scope all sessions, now and later)
SEND: nobody -> nobody
READ: nobody -> nobody
Source: %s; snapshot %s -> %s; pin %s -> checked after build
It runs as you, with no sandbox. It can do anything your user can do.
Ready-made artifact; runs: ["bin/plugin"]
%s
`, shown, old.Install.TreeSHA256[:12], source.TreeSHA256[:12], old.Install.ArtifactSHA256[:12], updateQuestion)
				assertPTYReviewScreen(t, session, updateQuestion+"\n", want, term)
				if got := readInstallStatus(t, state, "demo"); got.Revision != old.Revision {
					t.Fatal("cancelling the review changed the installation")
				}
			})
		})
	}
}

func assertPTYReviewScreen(t *testing.T, session *ptySession, prompt, want, term string) {
	t.Helper()
	session.waitFor(t, strings.ReplaceAll(prompt, "\n", "\r\n"), time.After(20*time.Second))
	got := strings.ReplaceAll(session.output(), "\r\n", "\n")
	if got != want {
		t.Fatalf("review screen differs:\ngot  %q\nwant %q", got, want)
	}
	answer := "n"
	if term == "dumb" {
		answer += "\n"
	}
	session.typeText(t, answer)
	session.assertExitThenShellGetsInput(t, "0")
}

// Positive raw and cooked paths use the production terminal detector. A key
// arriving after approval belongs to the owner shell, never a prefetched read.
func TestPluginInstallRealTerminalApproves(t *testing.T) {
	binary := checkRealBinary(t)
	for _, mode := range []struct{ term, answer string }{{"xterm-256color", "y"}, {"dumb", "yes\n"}} {
		t.Run(mode.term, func(t *testing.T) {
			store, _ := pluginOwnerFixture(t)
			session := startPTYInstall(t, binary, store.Dir(), nativeInstallFolder(t), mode.term)
			session.answer(t, time.After(20*time.Second), [2]string{"Install it?", mode.answer})
			session.waitFor(t, "Installed. Start it with: zalki plugins run demo", time.After(20*time.Second))
			session.assertExitThenShellGetsInput(t, "0")
			status := readInstallStatus(t, store.Dir(), "demo")
			if status.Install == nil || status.Install.InstalledBy != "terminal" || !status.Enabled {
				t.Fatal("real confirmation did not record terminal", status)
			}
		})
	}
}

func TestPluginInstallRealTerminalCancelKeys(t *testing.T) {
	binary := checkRealBinary(t)
	for _, key := range []string{"\r", "n", "q", "\x1b", "\x03"} {
		t.Run(fmt.Sprintf("key-%x", key), func(t *testing.T) {
			store, _ := pluginOwnerFixture(t)
			session := startPTYInstall(t, binary, store.Dir(), nativeInstallFolder(t), "xterm-256color")
			session.answer(t, time.After(20*time.Second), [2]string{"Install it?", key})
			session.waitFor(t, "Cancelled. Nothing was installed.", time.After(20*time.Second))
			session.assertExitThenShellGetsInput(t, "0")
			assertNothingInstalled(t, store.Dir())
		})
	}
}

// stopPTYInstall owns the sole Wait. No asynchronous Wait may run beside it.
func stopPTYInstall(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	stopPTYInstallWith(t, cmd, cmd.Wait)
}

func stopPTYInstallWith(t *testing.T, cmd *exec.Cmd, wait func() error) {
	t.Helper()
	if cmd.ProcessState != nil {
		return
	}
	if err := signalPTYInstallGroup(cmd); err != nil {
		t.Errorf("PTY cleanup could not confirm group cleanup: %v", err)
	}
	_ = cmd.Process.Kill()
	waited := make(chan struct{})
	go func() { _ = wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(10 * time.Second):
		t.Error("the shell and zalki were not reaped")
	}
}

func signalPTYInstallGroup(cmd *exec.Cmd) error {
	if cmd.ProcessState != nil {
		return errors.New("PTY leader already reaped; group signal refused")
	}
	// leader-unreaped: this exclusive owner has not started Wait. The kernel
	// query must still identify the original child as leader of its own group.
	group, err := readPTYInstallGroup(cmd.Process.Pid)
	if err != nil {
		return fmt.Errorf("read owned PTY group for %d: %w", cmd.Process.Pid, err)
	}
	if group != cmd.Process.Pid || group == syscall.Getpgrp() {
		return errors.New("PTY child no longer leads its own isolated group")
	}
	err = syscall.Kill(-group, syscall.SIGKILL)
	if err == nil {
		return nil
	}
	if errors.Is(err, syscall.EPERM) {
		if ptyInstallGroupExited(cmd.Process.Pid) {
			return nil
		}
		return fmt.Errorf("PTY group %d signal: %w; strict zombie proof refused", group, err)
	}
	return fmt.Errorf("PTY group %d signal: %w", group, err)
}
