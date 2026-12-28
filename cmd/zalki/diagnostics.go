package main

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func newListCommand(opts *commandOptions) *cobra.Command {
	var asJSON, all, complete bool
	cmd := &cobra.Command{
		Use: "list", Short: "List registered sessions", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			service, err := opts.service()
			if err != nil {
				return err
			}
			skipped, err := listSessions(cmd, viewOf(service), asJSON, all, complete)
			return listResult(skipped, err, complete)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	cmd.Flags().BoolVar(&all, "all", false, "also list sessions that are hidden as idle")
	cmd.Flags().BoolVar(&complete, "complete", false, fmt.Sprintf("exit with status %d if a session record could not be read, so the list may be incomplete (the list and the note are printed as usual)", exitListIncomplete))
	return cmd
}

// listResult is the result of the list command: a failure stays the failure, and
// with --complete a list that skipped records ends with errListIncomplete.
func listResult(skipped int, err error, complete bool) error {
	if err != nil {
		return err
	}
	if complete && skipped > 0 {
		return errListIncomplete
	}
	return nil
}

// exitListIncomplete is the exit status of `zalki list --complete` when a session record
// could not be read. The list was printed in full.
const exitListIncomplete = 3

// errListIncomplete is returned by list --complete after it printed everything.
// Its exit status is chosen by identity (commandExitCode).
var errListIncomplete = fmt.Errorf("the session list is incomplete: %w", errReported)

func runList(cmd *cobra.Command, port diagnosticsPort, asJSON, all bool) error {
	_, err := listSessions(cmd, port, asJSON, all, false)
	return err
}

// listSessions prints the list and returns how many records it could not read.
// With complete, a name or replacement record that cannot be read counts too, and
// is noted: a name in it would reach a chat, so the aliases may be incomplete.
func listSessions(cmd *cobra.Command, port diagnosticsPort, asJSON, all, complete bool) (int, error) {
	list, err := port.ListWithAliases()
	if err != nil {
		return 0, recordsFailure("Zalki could not read the session records.", err)
	}
	sessions, aliases, skipped := list.Sessions, list.Aliases, list.Skipped
	if skipped > 0 {
		mark := markText(cmd.ErrOrStderr(), markNote)
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\nNext: run zalki doctor to see why.\n", mark, skippedRecordsLine(skipped))
	}
	skipped += unreadNamesNote(cmd, list.UnreadNames, complete)
	if err := noticeExitedSessions(cmd, port); err != nil {
		return skipped, err
	}
	if asJSON {
		return skipped, encodeOutput(cmd, listRows(sessions, aliases))
	}
	now := time.Now()
	limits := port.SessionLimits()
	hidden := 0
	if !all {
		sessions, hidden = limits.HideIdleSessions(sessions, now)
	}
	if len(sessions) == 0 && hidden > 0 {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "No sessions have shown activity lately."); err != nil {
			return skipped, err
		}
	} else if err := printSessions(cmd, sessions, listedChatFacts(cmd, port, sessions), limits, now); err != nil {
		return skipped, err
	}
	if hidden > 0 {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\nNext: zalki list --all shows them; zalki prune --idle-older-than 336h retires the ones you do not need.\n", markText(cmd.ErrOrStderr(), markNote), hiddenIdleLine(hidden, limits.HideIdleAfter))
	}
	return skipped, nil
}

// listRow is a row of list --json: the session as it is, and the other names that
// reach the chat. aliases is always there, and it is [] when the chat has none.
type listRow struct {
	model.Session
	Aliases []string `json:"aliases"`
}

func listRows(sessions []model.Session, aliases map[string][]string) []listRow {
	rows := make([]listRow, len(sessions))
	for i, v := range sessions {
		rows[i] = listRow{Session: v, Aliases: append([]string{}, aliases[v.ID]...)}
	}
	return rows
}

// hiddenIdleLine says how many sessions the list leaves out and why.
func hiddenIdleLine(n int, after time.Duration) string {
	return fmt.Sprintf("%s hidden (no activity for more than %s, owner not known).", countOf(n, "idle session is", "idle sessions are"), bus.AgeWords(after))
}

// sessionRecordsNext is the one next step when the session records cannot be
// read at all.
const sessionRecordsNext = "run zalki doctor; the Zalki log has the details."

// recordsFailure is the failure of a command that could not use the session records. When the cause
// is a state folder that is itself a symbolic link, it says so and names the real path, instead of
// sending the user to the doctor, which fails for the same reason.
func recordsFailure(what string, cause error) error {
	var linked *fsutil.LinkedDirError
	if errors.As(cause, &linked) {
		return failure("state directory is a symbolic link: "+plainText(linked.Path)+"; use its real path "+plainText(linked.Real)+" with --state or ZALKI_STATE",
			"run the command again with --state "+plainText(linked.Real), cause)
	}
	return failure(what, sessionRecordsNext, cause)
}

// unreadNamesNote notes the records of names that cannot be read and returns how many,
// but only with --complete: without it the list is printed as it always was.
func unreadNamesNote(cmd *cobra.Command, n int, complete bool) int {
	if !complete || n == 0 {
		return 0
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", markText(cmd.ErrOrStderr(), markNote), unreadNamesLine(n))
	return n
}

// unreadNamesLine says that records of names cannot be read, so a chat may have more names.
func unreadNamesLine(n int) string {
	return countOf(n, "name or replacement record cannot be read", "name or replacement records cannot be read") + ", so some aliases may be missing."
}

func skippedRecordsLine(n int) string {
	if n == 1 {
		return "1 session record cannot be read, so it is not listed."
	}
	return fmt.Sprintf("%d session records cannot be read, so they are not listed.", n)
}

func newDoctorCommand(opts *commandOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "doctor", Short: "Check the setup: clients, sessions, builds and plugins", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			service, err := opts.service()
			if err != nil {
				return err
			}
			return runDoctor(cmd, opts, viewOf(service), service.Store, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	return cmd
}

// newDoctorOutput is the JSON report before the adapter sections. The checks
// and summary keys are reserved here, so that no adapter section can take them.
func newDoctorOutput(state string, report bus.DiagnosticReport, background doctorBackgroundView) map[string]any {
	return map[string]any{"state": state,
		"agents":  report.Agents,
		"runtime": report.Runtime, "runtimes": report.Runtimes, "untracked_processes": report.UntrackedProcesses,
		"sessions": report.Sessions, "notes": report.Notes, "foreign_hooks": report.ForeignHooks,
		"plugins_background": background,
		"checks":             []doctorCheck{}, "summary": doctorSummary{}}
}

// The plugin section reads the plugin records, so it takes the store itself.
// With a problem found the exit code is 1; the result is printed first.
func runDoctor(cmd *cobra.Command, opts *commandOptions, port diagnosticsPort, store bus.Store, asJSON bool) error {
	report, err := port.Diagnostics(cmd.Context())
	if err != nil {
		return recordsFailure("Zalki could not collect the doctor report.", err)
	}
	background := doctorBackground(cmd, opts, store)
	out := newDoctorOutput(port.Dir(), report, background)
	recorded, recordReason := readInstallRecord(opts)
	var clientChecks []doctorCheck
	if recordReason == "" && anyClientFound(report) {
		clientChecks = settingsChecks(opts)
	}
	adapterOpts := *opts
	adapterOpts.registry = store.Registry()
	clientChecks = append(clientChecks, adapterSections(&adapterOpts, report, out, recorded, recordReason)...)
	hosted := oldHostedServers(recordedServers(store.Registry()), report.Runtimes)
	checks := coreChecks(doctorFacts{report: report, recordReason: recordReason, stateDir: opts.snapshot.Paths.StateDir.Value, background: background, clientChecks: clientChecks, hosted: hosted})
	checks = append(checks, foreignHooksChecks(report.ForeignHooks, time.Now(), slices.Contains(store.Registry().Kinds(), "grok"))...)
	if opts.snapshot != nil {
		checks = append(checks, wakeLimitCheck(opts.snapshot.Settings.WakesPerPair.Value, opts.snapshot.Settings.WakesPerReceiver.Value))
		if logCheck, present := customLogCheck(opts.snapshot.Settings); present {
			checks = append(checks, logCheck)
		}
	}
	summary := summarize(checks)
	out["checks"], out["summary"] = checks, summary
	if asJSON {
		err = encodeOutput(cmd, out)
	} else {
		err = printDoctor(cmd, checks, summary)
	}
	if err == nil && summary.Problems > 0 {
		return errReported
	}
	return err
}

func newPruneCommand(opts *commandOptions) *cobra.Command {
	var dryRun, asJSON bool
	var selected []string
	var idleOlderThan time.Duration
	retiredOlderThan := bus.DefaultRetiredRetention
	cmd := &cobra.Command{
		Use: "prune", Short: "Retire stale registrations and delete old retired records, keeping message history", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if retiredOlderThan < 0 {
				return errors.New("retired retention window must not be negative")
			}
			if idleOlderThan < 0 {
				return errors.New("idle window must not be negative")
			}
			service, err := opts.service()
			if err != nil {
				return err
			}
			retention := opts.snapshot.Settings.RetiredOlderThan.Value
			if cmd.Flags().Changed("retired-older-than") {
				retention = retiredOlderThan
			}
			return runPrune(cmd, viewOf(service), dryRun, selected, pruneWindows{retired: retention, idle: idleOlderThan}, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview confirmed stale sessions, exited runtimes, and expired retired records without changing them")
	cmd.Flags().StringArrayVar(&selected, "session", nil, "explicitly retire this exact kind:UUID, even if owner liveness is unknown; repeatable")
	cmd.Flags().DurationVar(&idleOlderThan, "idle-older-than", 0, "also retire sessions of unknown owner with no activity for longer than this, such as 336h; 0 (the default) retires none; message history is kept")
	cmd.Flags().DurationVar(&retiredOlderThan, "retired-older-than", bus.DefaultRetiredRetention, "delete retired session records older than this duration; 0 deletes every retired record; message history is kept")
	return cmd
}

// pruneWindows are the two ages of prune: retired records older than retired
// are deleted; sessions of unknown owner idle longer than idle (if not zero) are retired.
type pruneWindows struct{ retired, idle time.Duration }

func runPrune(cmd *cobra.Command, port diagnosticsPort, dryRun bool, selected []string, windows pruneWindows, asJSON bool) error {
	report, err := port.PruneIdle(dryRun, selected, windows.retired, windows.idle)
	if err != nil {
		return failure("Zalki could not clean up the session records.", sessionRecordsNext, err)
	}
	if !dryRun {
		if err := noticeExitedSessions(cmd, port); err != nil {
			return err
		}
	}
	if asJSON {
		return encodeOutput(cmd, report)
	}
	return printPrune(cmd, report)
}

// Notice delivery is best effort; journal observation failures remain fatal.
func noticeExitedSessions(cmd *cobra.Command, port diagnosticsPort) error {
	err := port.NoticeExitedSessions(cmd.Context())
	var delivery *bus.NoticeDeliveryError
	if !errors.As(err, &delivery) {
		return err
	}
	// The receipt retains details; do not echo native errors or message text.
	_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Warning: a completion notice could not be delivered; see its receipt.")
	return nil
}
