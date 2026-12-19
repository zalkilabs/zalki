package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// cancelSignals cancel the command context. plugins install gives them their
// default action back at the first cancel (restoreSignalsOnCancel).
var cancelSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

func main() {
	ctx, cancel := commandSignalContext()
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		printError(os.Stderr, err)
		os.Exit(commandExitCode(err))
	}
}

// supervisorExitCode: the supervisor's two special outcomes, matched by
// direct identity (a joined or wrapped error is an ordinary failure): 75
// asks launchd for a new controller, 0 is a permanent setup error a
// restart cannot help. ok is false for every other error.
func supervisorExitCode(err error) (code int, ok bool) {
	if err == errZalkiReplaced { //nolint:errorlint // Direct identity on purpose: a joined or wrapped error is an ordinary failure.
		return exitReplaced, true
	}
	if err == errUnsafePluginsDir { //nolint:errorlint // Direct identity on purpose, as above.
		return 0, true
	}
	return 0, false
}

func run(ctx context.Context, argv []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cmd := newRootCommand(home, argv...)
	cmd.SetIn(os.Stdin)
	cmd.SetOut(os.Stdout)
	cmd.SetErr(os.Stderr)
	cmd.SetArgs(argv)
	return cmd.ExecuteContext(ctx)
}

// pluginOwnerExitCode follows shell status conventions for the foreground child.
func pluginOwnerExitCode(exit *exec.ExitError) int {
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exit.ExitCode()
}

// Keep the native signal as a typed cause so a foreground command can avoid
// forwarding a second terminal INT while still forwarding TERM/HUP to its child.
type commandSignalError struct{ signal os.Signal }

func (*commandSignalError) Unwrap() error   { return context.Canceled }
func (e *commandSignalError) Error() string { return fmt.Sprintf("%s signal received", e.signal) }

func commandSignalContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.Background())
	incoming := make(chan os.Signal, 1)
	signal.Notify(incoming, cancelSignals...)
	go func() {
		select {
		case sig := <-incoming:
			cancel(&commandSignalError{signal: sig})
		case <-ctx.Done():
		}
	}()
	stop := func() { signal.Stop(incoming); cancel(nil) }
	return context.WithValue(ctx, signalContextKey{}, ctx), stop
}

func cancelOwnerCommand(ctx context.Context, process *os.Process) error {
	var cause *commandSignalError
	if errors.As(context.Cause(ctx), &cause) {
		if cause.signal == os.Interrupt {
			return os.ErrProcessDone
		}
		return process.Signal(cause.signal)
	}
	return process.Signal(os.Interrupt)
}
