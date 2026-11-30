package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/install"
)

func newUninstallCommand(opts *commandOptions) *cobra.Command {
	var f changeFlags
	var asJSON bool
	cmd := &cobra.Command{
		Use: "uninstall", Short: "Remove the Zalki hooks and MCP entries from your clients, keeping message history", Args: cobra.NoArgs,
		Long: "Lists the files Zalki will change, asks one question, then removes only the entries Zalki wrote and keeps a backup of each file. " +
			"Use --yes to skip the question, or --dry-run to print what would change.",
		RunE: func(cmd *cobra.Command, _ []string) error { return runUninstall(cmd, opts, f, asJSON) },
	}
	addChangeFlags(cmd, &f)
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	return cmd
}

func runUninstall(cmd *cobra.Command, opts *commandOptions, f changeFlags, asJSON bool) error {
	service, err := opts.service()
	if err != nil {
		return err
	}
	request, err := installRequest(opts, service, "uninstall")
	if err != nil {
		return err
	}
	declare := installDeclarations(opts.registry, opts.snapshot.Paths.ConfigFile.Value)
	if !f.dryRun && !f.yes {
		preview, err := install.Manage(declare, request)
		if err != nil {
			return err
		}
		if ok, err := confirmChange(cmd, "uninstall", preview, opts.home); err != nil || !ok {
			return err
		}
	}
	request.Apply = !f.dryRun
	report, err := install.Manage(declare, request)
	if err != nil {
		return err
	}
	if target := newLoginItemTarget(opts, service.Store.Dir()); target != nil {
		note, err := target.uninstallNote(cmd.Context(), request.Apply)
		if note != "" {
			report.Notes = append(report.Notes, note)
		}
		if err != nil {
			return errors.Join(printUninstall(cmd, opts, report, asJSON), err)
		}
	}
	return errors.Join(printUninstall(cmd, opts, report, asJSON), skippedClientsError(report))
}

// printUninstall prints the result of an uninstall: the JSON report with
// --json, otherwise the words.
func printUninstall(cmd *cobra.Command, opts *commandOptions, report install.Report, asJSON bool) error {
	if asJSON {
		return encodeOutput(cmd, report)
	}
	out := cmd.OutOrStdout()
	if len(report.Paths) == 0 {
		if err := printNotes(out, report.Notes); err != nil {
			return err
		}
		if len(report.Skipped) > 0 {
			return nil
		}
		_, err := fmt.Fprintln(out, "Nothing to remove: Zalki is not set up in your clients.")
		return err
	}
	head := "Done: removed Zalki from " + countOf(len(report.Paths), "file", "files") + ". Message history was kept."
	if report.DryRun {
		head = "Preview only, nothing changed. It would remove Zalki from " + countOf(len(report.Paths), "file", "files") + " and keep a backup of each."
	}
	if _, err := fmt.Fprintln(out, head); err != nil {
		return err
	}
	for _, line := range uninstallFileLines(report, opts.home) {
		if _, err := fmt.Fprintln(out, "  "+line); err != nil {
			return err
		}
	}
	if err := printNotes(out, report.Notes); err != nil {
		return err
	}
	next := "Next: restart your clients so they stop loading Zalki."
	if report.DryRun {
		next = "Next: to apply, run the same command without --dry-run."
	}
	_, err := fmt.Fprintln(out, next)
	return err
}

// printNotes prints each note on its own line.
func printNotes(out io.Writer, notes []string) error {
	for _, note := range notes {
		if _, err := fmt.Fprintln(out, plainText(note)); err != nil {
			return err
		}
	}
	return nil
}

// uninstallFileLines is one line for each changed file: its client, the path
// and, when the run applied, the backup that keeps the old file. A path under
// the home folder starts with ~. Files of no client come last, under Zalki.
func uninstallFileLines(report install.Report, home string) []string {
	short := func(path string) string {
		if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok && home != "" {
			return "~" + string(filepath.Separator) + rest
		}
		return plainText(path)
	}
	lines := make([]string, 0, len(report.Paths))
	for _, path := range report.Paths {
		label := report.Clients[path]
		if label == "" {
			label = "Zalki"
		}
		line := label + ": " + short(path)
		if backup := report.Backups[path]; backup != "" {
			line += " (backup: " + short(backup) + ")"
		}
		lines = append(lines, line)
	}
	sort.SliceStable(lines, func(i, j int) bool {
		zi, zj := strings.HasPrefix(lines[i], "Zalki: "), strings.HasPrefix(lines[j], "Zalki: ")
		if zi != zj {
			return zj
		}
		return lines[i] < lines[j]
	})
	return lines
}
