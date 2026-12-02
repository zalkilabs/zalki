package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// Only owner record names are considered; unrelated artifacts are never opened.
var pluginRecordName = regexp.MustCompile(`^([a-z][a-z0-9-]{0,31})\.json$`)

func newPluginListCommand(opts *commandOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "list", Short: "List installed plugins by claimed identity and current access", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			service, err := opts.service()
			if err != nil {
				return err
			}
			if asJSON {
				return printPluginListJSON(cmd, service.Store, newLoginItemTarget(opts, service.Store.Dir()))
			}
			lines, err := pluginListLines(service.Store)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	return cmd
}

// pluginRecordFile is one owner record of the plugins folder.
type pluginRecordFile struct {
	name    string
	regular bool
}

// pluginRecordFiles lists the owner records of the plugins folder. A missing
// folder has none; a link, a file or an unreadable folder is an error.
func pluginRecordFiles(store bus.Store) ([]pluginRecordFile, error) {
	dir := filepath.Join(store.Dir(), "plugins")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, pluginsFolderProblem(dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, pluginsFolderProblem(dir, nil)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, pluginsFolderProblem(dir, err)
	}
	var files []pluginRecordFile
	for _, entry := range entries {
		if match := pluginRecordName.FindStringSubmatch(entry.Name()); match != nil {
			files = append(files, pluginRecordFile{name: match[1], regular: entry.Type().IsRegular()})
		}
	}
	return files, nil
}

// printPluginListJSON prints a JSON array with one object for each installed
// plugin, the one `plugins status --json` prints. A record that cannot be read
// is {"plugin": NAME, "unreadable": true}.
func printPluginListJSON(cmd *cobra.Command, store bus.Store, target *loginItemTarget) error {
	files, err := pluginRecordFiles(store)
	if err != nil {
		return err
	}
	items := make([]any, 0, len(files))
	for _, file := range files {
		status, err := pluginStatusForDisplay(store, file.name)
		if err != nil || !file.regular {
			items = append(items, map[string]any{"plugin": file.name, "unreadable": true})
			continue
		}
		items = append(items, pluginStatusFor(cmd, store.Dir(), file.name, status, target))
	}
	return encodeOutput(cmd, items)
}

func pluginListLines(store bus.Store) ([]string, error) {
	files, err := pluginRecordFiles(store)
	if err != nil {
		return nil, err
	}
	groups := map[string][]string{}
	for _, file := range files {
		group, line := pluginListEntry(store, file.name, file.regular)
		groups[group] = append(groups[group], line)
	}
	if len(groups) == 0 {
		return []string{"No plugins are installed."}, nil
	}
	return pluginSortedGroups(groups), nil
}

func pluginListEntry(store bus.Store, name string, regular bool) (string, string) {
	if !regular {
		return "Unreadable plugin records", "  " + name + "  unreadable: " + pluginRecordDetail(store, name, pluginRecordCause(statefile.ErrInvalidFile))
	}
	status, err := pluginfeed.NewPluginFeed(store, name).PluginStatus()
	if errors.Is(err, pluginfeed.ErrPluginRecordUnreadable) {
		return "Unreadable plugin records", "  " + name + "  " + err.Error()
	}
	if err != nil {
		return "Unreadable plugin records", "  " + name + "  unreadable: " + pluginRecordDetail(store, name, pluginRecordCause(err))
	}
	if status.ID == "" {
		return "Unreadable plugin records", "  " + name + "  unreadable: " + pluginRecordDetail(store, name, "it is no longer installed")
	}
	group, version := "Manual plugins (no installation receipt)", "unknown version"
	if status.Install != nil {
		group, version = plainText(status.Install.ID)+" (author's claim)", plainText(status.Install.Version)
	}
	state := "disabled"
	if status.Enabled {
		view, run, ok := readRunView(store.Dir(), name, status, time.Now())
		state = "enabled; " + runPhrase(name, view, run, ok) + notifySuffix(run, ok)
	}
	line := fmt.Sprintf("  %s  %s  %s; scope %s; %s; SEND %d; READ %d; installed by %s",
		name, version, state, pluginEffectiveScope(status.Scope), pluginEligibleSnapshot(store, status), len(status.Access.Send), len(status.Access.Read), pluginInstallerText(status.Install))
	if address := pluginAddress(status); address != "" {
		line += "; address " + address
	}
	return group, line
}

func pluginSortedGroups(groups map[string][]string) []string {
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	count := len(names)
	for _, group := range groups {
		count += len(group)
	}
	lines := make([]string, 0, count)
	for _, name := range names {
		lines = append(lines, name)
		sort.Strings(groups[name])
		lines = append(lines, groups[name]...)
	}
	return lines
}
