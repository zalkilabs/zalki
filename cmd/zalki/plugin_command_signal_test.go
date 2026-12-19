//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPluginCommandEntryTerminalInterruptFinishesCleanup(t *testing.T) {
	binary := checkRealBinary(t)
	script := `finish() {
 trap 'printf second-interrupt; exit 98' INT
 printf 'cleanup started\n'
 while [ ! -f release ]; do /bin/sleep .01; done
 printf 'cleanup complete\n'
 exit 29
}
trap finish INT
printf 'owner child ready\n'
while :; do IFS= read -r line || :; done
`
	store, _ := ownerEntryFixture(t, "demo", script)
	session := startPTYCommand(t, binary, store.Dir(), "dumb", "demo")
	deadline := time.After(15 * time.Second)
	session.waitFor(t, "owner child ready", deadline)
	session.typeText(t, "\x03")
	session.waitFor(t, "cleanup started", deadline)
	if strings.Contains(session.output(), "zalki exited") {
		t.Fatal("wrapper ended before cleanup release", session.output())
	}
	if err := os.WriteFile(filepath.Join(store.Dir(), "plugins", "demo.data", "release"), []byte("release"), 0600); err != nil {
		t.Fatal(err)
	}
	session.waitFor(t, "cleanup complete", deadline)
	session.assertExitThenShellGetsInput(t, "29")
}

func TestPluginCommandEntryWrapperTerminationFinishesCleanup(t *testing.T) {
	binary := checkRealBinary(t)
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) { checkOwnerWrapperTermination(t, binary, sig) })
	}
}

func checkOwnerWrapperTermination(t *testing.T, binary string, sig os.Signal) {
	t.Helper()
	script := `trap 'printf INT > cleanup; exit 27' INT
trap 'printf TERM > cleanup; exit 27' TERM
trap 'printf HUP > cleanup; exit 27' HUP
printf ready > ready
while :; do IFS= read -r line || :; done
`
	store, _ := ownerEntryFixture(t, "demo", script)
	input, keepOpen, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer keepOpen.Close()
	cmd := exec.CommandContext(t.Context(), binary, "--state", store.Dir(), "--log-level", "off", "demo")
	cmd.Env = append(os.Environ(), "ZALKI_ACTOR=", "ZALKI_CAPABILITY=")
	cmd.Stdin = input
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	folder := filepath.Join(store.Dir(), "plugins", "demo.data")
	pluginOwnerEventually(t, func() bool {
		b, err := os.ReadFile(filepath.Join(folder, "ready"))
		return err == nil && string(b) == "ready"
	})
	if err := cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 27 {
			t.Fatal("wrapper did not preserve handled status", err, output.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("wrapper termination did not finish")
	}
	cleanup, err := os.ReadFile(filepath.Join(folder, "cleanup"))
	want := "TERM"
	if sig == syscall.SIGHUP {
		want = "HUP"
	}
	if err != nil || string(cleanup) != want {
		t.Fatal("wrapper skipped child cleanup", err)
	}
}

func TestPluginCommandSignalCauseKeepsCancellationContract(t *testing.T) {
	cause := &commandSignalError{signal: os.Interrupt}
	if !errors.Is(cause, context.Canceled) || cause.Error() != "interrupt signal received" {
		t.Fatal("signal cause changed", cause)
	}
	ctx, stop := commandSignalContext()
	stop()
	if ctx.Err() != context.Canceled || context.Cause(ctx) != context.Canceled { //nolint:errorlint // Explicit stop must retain the canonical unwrapped cause.
		t.Fatal("explicit stop was not ordinary cancellation", ctx.Err(), context.Cause(ctx))
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	if context.Cause(ctx) != cause || !errors.Is(cancelOwnerCommand(ctx, nil), os.ErrProcessDone) { //nolint:errorlint // Preserve the original comparable signal-cause identity.
		t.Fatal("terminal INT was forwarded again")
	}
}
