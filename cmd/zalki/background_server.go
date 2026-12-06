package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// backgroundServerOf is replaced by tests.
var backgroundServerOf = func(adapter agent.Adapter) (agent.BackgroundServer, bool) {
	host, ok := adapter.(agent.BackgroundServerAdapter)
	if !ok {
		return agent.BackgroundServer{}, false
	}
	return host.BackgroundServer()
}

const restartCheckEvery = 200 * time.Millisecond

// hostedServers is a client's background server and the running Zalki servers
// of an older build that it holds.
type hostedServers struct {
	kind, label string
	server      agent.BackgroundServer
	runtimes    []bus.RuntimeInfo
}

type recordedServer struct {
	kind, label string
	server      agent.BackgroundServer
}

func recordedServers(registry *agent.Registry) []recordedServer {
	var found []recordedServer
	for _, kind := range registry.Kinds() {
		adapter, err := registry.Lookup(kind)
		if err != nil {
			continue
		}
		if server, ok := backgroundServerOf(adapter); ok {
			found = append(found, recordedServer{kind: kind, label: adapter.Descriptor().Label, server: server})
		}
	}
	return found
}

// oldHostedServers finds the Zalki servers of an older build under each
// recorded background server. A server it holds none of is left out.
func oldHostedServers(recorded []recordedServer, runtimes []bus.RuntimeInfo) []hostedServers {
	var found []hostedServers
	for _, record := range recorded {
		hosted := hostedServers{kind: record.kind, label: record.label, server: record.server}
		for _, runtime := range runtimes {
			if oldBuild(runtime) && servedBy(record.server, runtime) {
				hosted.runtimes = append(hosted.runtimes, runtime)
			}
		}
		if len(hosted.runtimes) > 0 {
			found = append(found, hosted)
		}
	}
	return found
}

// oldBuild says whether the process runs another build than the file it was
// started from now holds, or that file is gone.
func oldBuild(runtime bus.RuntimeInfo) bool {
	if runtime.NeedsRestart {
		return true
	}
	_, err := os.Stat(runtime.Binary)
	return runtime.Binary != "" && runtime.LoadedBuild != "" && errors.Is(err, os.ErrNotExist)
}

// servedBy says whether the running MCP server is a child of the background
// server. For a server that is not confirmed, a parent with its program name counts.
func servedBy(server agent.BackgroundServer, runtime bus.RuntimeInfo) bool {
	if runtime.Role != "mcp" || runtime.Process == nil {
		return false
	}
	info, err := procwatch.Read(runtime.PID)
	if err != nil || info.Start != runtime.Process.Start {
		return false
	}
	if server.PID > 0 {
		return info.PPID == server.PID
	}
	parent, err := procwatch.Executable(info.PPID)
	return err == nil && filepath.Base(parent) == server.Program
}

// hostedThreads lists the chats of the old servers, and the chats of that client
// that were last seen working, with what Zalki last saw them do.
func hostedThreads(sessions []model.SessionDiagnostic, hosted hostedServers) []string {
	served := map[string]bool{}
	unnamed := 0
	for _, runtime := range hosted.runtimes {
		if len(runtime.Actors) == 0 {
			unnamed++
		}
		for _, actor := range runtime.Actors {
			served[actor] = true
		}
	}
	var lines []string
	for _, session := range sessions {
		busy := session.State == model.StateBusy || session.State == model.StateApproval
		if session.Kind != hosted.kind || session.Retired || (!served[session.ID] && !busy) {
			continue
		}
		delete(served, session.ID)
		name := session.ID
		if session.Name != "" {
			name = session.Name + " (" + session.ID + ")"
		}
		lines = append(lines, "  "+plainText(name)+": "+threadActivity(session.State))
	}
	for actor := range served {
		lines = append(lines, "  "+plainText(actor)+": unknown")
	}
	slices.Sort(lines)
	if unnamed > 0 {
		lines = append(lines, "  "+countOf(unnamed, "thread that Zalki cannot name", "threads that Zalki cannot name")+": unknown")
	}
	return lines
}

func threadActivity(state model.SessionState) string {
	switch state {
	case model.StateBusy:
		return "busy"
	case model.StateApproval:
		return "waiting for approval"
	case model.StateReady:
		return "idle"
	case model.StateRetired:
	}
	return "unknown"
}

// insideServer is replaced by tests.
var insideServer = runsUnder

// runsUnder says whether pid started this process, directly or not.
func runsUnder(pid int) bool {
	next := os.Getppid()
	for range 64 {
		if next == pid {
			return true
		}
		info, err := procwatch.Read(next)
		if err != nil || info.PPID <= 1 {
			return false
		}
		next = info.PPID
	}
	return false
}

func restartSteps(label string, server agent.BackgroundServer) string {
	return "from a terminal outside " + label + ", run " + strings.Join(server.Restart, " ") + ", then reopen your threads with " + server.Resume
}

// hostedChecks are the doctor's notes. Doctor only reads: it never restarts.
func hostedChecks(found []hostedServers) []doctorCheck {
	checks := make([]doctorCheck, 0, len(found))
	for _, hosted := range found {
		servers := countOf(len(hosted.runtimes), "Zalki server", "Zalki servers") + " of an older build"
		steps := restartSteps(hosted.label, hosted.server)
		check := doctorCheck{Name: hosted.label + ": its background server runs " + servers, Status: checkNote, Fix: steps}
		if hosted.server.PID == 0 {
			check.Name = hosted.label + ": a background server may run " + servers
			check.Fix = "if it is the background server of " + hosted.label + ", " + steps
		}
		checks = append(checks, check)
	}
	return checks
}

// offerServerRestart runs after an upgrade. When a client's background server
// still holds Zalki servers of an older build, it asks once whether to restart
// it. Without a yes it changes nothing. The upgrade itself has succeeded, so
// nothing here fails the command.
func offerServerRestart(cmd *cobra.Command, opts *commandOptions) error {
	store, report, recorded, err := serverState(cmd.Context(), opts)
	if err != nil {
		opts.logger.WarnContext(cmd.Context(), "upgrade.background_server_unchecked", "error", err.Error())
		return nil
	}
	for _, hosted := range oldHostedServers(recorded, report.Runtimes) {
		if err := offerRestart(cmd, opts, store, report.Sessions, hosted); err != nil {
			return err
		}
	}
	return nil
}

// serverState reads the running Zalki processes, only when a client has a
// background server on record.
func serverState(ctx context.Context, opts *commandOptions) (bus.Store, bus.DiagnosticReport, []recordedServer, error) {
	service, err := opts.service()
	if err != nil {
		return bus.Store{}, bus.DiagnosticReport{}, nil, err
	}
	recorded := recordedServers(service.Store.Registry())
	if len(recorded) == 0 {
		return bus.Store{}, bus.DiagnosticReport{}, nil, nil
	}
	report, err := service.Store.Diagnostics(ctx)
	return service.Store, report, recorded, err
}

func offerRestart(cmd *cobra.Command, opts *commandOptions, store bus.Store, sessions []model.SessionDiagnostic, hosted hostedServers) error {
	steps := restartSteps(hosted.label, hosted.server)
	if hosted.server.PID == 0 {
		return sayLine(cmd, hosted.label+": a background server may still run an older Zalki build. Zalki did not restart it. If it is the background server of "+hosted.label+", "+steps+".")
	}
	stale := hosted.label + ": its background server still runs an older Zalki build."
	// A restart from inside would wait for the very work that runs it.
	if insideServer(hosted.server.PID) {
		return sayLine(cmd, stale+" This command runs inside that server, so Zalki did not restart it. When you are ready, "+steps+".")
	}
	lines := append([]string{
		stale + " Closing " + hosted.label + " does not stop it.",
		"Threads, as Zalki last saw them (there may be others):",
	}, hostedThreads(sessions, hosted)...)
	for _, line := range lines {
		if err := sayLine(cmd, line); err != nil {
			return err
		}
	}
	yes, asked, err := askRestart(cmd)
	if err != nil || !yes {
		if err != nil {
			return err
		}
		reason := "Not restarted."
		if !asked {
			reason = "Not restarted, because there is no terminal to ask."
		}
		return sayLine(cmd, reason+" When you are ready, "+steps+".")
	}
	return restartAndCheck(cmd, opts, store, hosted)
}

// askRestart asks the one question. The second result is false without a terminal.
func askRestart(cmd *cobra.Command) (yes, asked bool, err error) {
	choice, restore := installTerminal(cmd.InOrStdin())
	defer restore()
	if choice == installNoTerminal {
		return false, false, nil
	}
	yes, err = askOnce(cmd.Context(), cmd, choice == installRawKeys, "Restart it now? This restarts every thread it runs: running work may stop, and you must reopen your threads. [y/N]")
	return yes, true, err
}

func restartAndCheck(cmd *cobra.Command, opts *commandOptions, store bus.Store, hosted hostedServers) error {
	if err := sayLine(cmd, "Restarting. Running work can delay this for a few minutes."); err != nil {
		return err
	}
	err := runServerRestart(cmd.Context(), hosted.server.Restart, opts.snapshot.Settings.CodexDaemonRestartWait.Value)
	if err == nil {
		err = checkRestart(cmd.Context(), store, hosted, opts.snapshot.Settings.CodexDaemonCheckWait.Value)
	}
	if err == nil {
		return sayLine(cmd, "Restarted. Reopen your threads with "+hosted.server.Resume+"; they then use the new build.")
	}
	opts.logger.WarnContext(cmd.Context(), "upgrade.background_server_restart_unconfirmed", "error", err.Error())
	if errors.Is(err, errRestartStillRuns) {
		return sayLine(cmd, "The restart is still running, and Zalki did not stop it. Wait for it to end, then check with zalki doctor.")
	}
	return sayLine(cmd, "Zalki could not confirm the restart ("+plainText(trimSentence(err))+"). To do it yourself, "+restartSteps(hosted.label, hosted.server)+".")
}

var errRestartStillRuns = errors.New("the restart command is still running")

// runServerRestart runs the client's own restart command and waits for it.
// Zalki never stops that command: a restart that is stopped half way can leave
// no background server. It runs in its own session, so Ctrl-C does not reach
// it, and writes to a file, so it can go on after Zalki ends.
func runServerRestart(ctx context.Context, words []string, wait time.Duration) error {
	output, err := os.CreateTemp("", "zalki-restart-*.log")
	if err != nil {
		return err
	}
	defer os.Remove(output.Name())                                                     //nolint:errcheck // A temporary file.
	defer output.Close()                                                               //nolint:errcheck // Only read after the command ends.
	command := exec.CommandContext(context.WithoutCancel(ctx), words[0], words[1:]...) //nolint:gosec // G204: fixed words declared by a compiled-in adapter
	command.Stdout, command.Stderr = output, output
	platform.DetachChild(command)
	if err := command.Start(); err != nil {
		return fmt.Errorf("the restart command failed: %w", err)
	}
	ended := make(chan error, 1)
	go func() { ended <- command.Wait() }()
	select {
	case err = <-ended:
	case <-ctx.Done():
		return errRestartStillRuns
	case <-time.After(wait):
		return errRestartStillRuns
	}
	if err == nil {
		return nil
	}
	return fmt.Errorf("the restart command failed: %w: %s", err, fileTail(output.Name(), 500))
}

// fileTail is the end of the restart command's output, for the error text.
func fileTail(path string, limit int) string {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the temporary file this process made
	if err != nil {
		return ""
	}
	if len(raw) > limit {
		return "..." + strings.TrimSpace(string(raw[len(raw)-limit:]))
	}
	return strings.TrimSpace(string(raw))
}

// checkRestart does not trust the exit status: the old Zalki processes must be
// gone, a new confirmed background server must run, and it must hold no old one.
func checkRestart(ctx context.Context, store bus.Store, before hostedServers, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		now, ok := backgroundServerNow(store.Registry(), before.kind)
		var missing error
		switch {
		case !allGone(before.runtimes):
			missing = errors.New("the old Zalki servers still run")
		case !ok || now.PID == 0 || now.PID == before.server.PID:
			missing = errors.New("no new background server is confirmed")
		default:
			return noOldServerUnder(ctx, store, recordedServer{kind: before.kind, label: before.label, server: now})
		}
		if time.Now().After(deadline) {
			return missing
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(restartCheckEvery):
		}
	}
}

func backgroundServerNow(registry *agent.Registry, kind string) (agent.BackgroundServer, bool) {
	adapter, err := registry.Lookup(kind)
	if err != nil {
		return agent.BackgroundServer{}, false
	}
	return backgroundServerOf(adapter)
}

// allGone says whether none of the old processes still runs. A process that
// cannot be inspected is not counted as gone.
func allGone(runtimes []bus.RuntimeInfo) bool {
	for _, runtime := range runtimes {
		info, err := procwatch.Read(runtime.PID)
		switch {
		case procwatch.Gone(err):
		case err != nil || (!info.Zombie && info.Start == runtime.Process.Start):
			return false
		}
	}
	return true
}

func noOldServerUnder(ctx context.Context, store bus.Store, record recordedServer) error {
	report, err := store.Diagnostics(ctx)
	if err != nil {
		return err
	}
	if len(oldHostedServers([]recordedServer{record}, report.Runtimes)) > 0 {
		return errors.New("the new background server still holds an old Zalki server")
	}
	return nil
}
