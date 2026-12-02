package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func newPluginOwnerCommand(opts *commandOptions, action string) *cobra.Command {
	var scope string
	var executable string
	var asJSON bool
	cmd := &cobra.Command{
		Long: pluginTrustNotice,
		Use:  action + " NAME", Short: "Manage a local plugin's grants and enabled state", Args: func(cmd *cobra.Command, args []string) error {
			if action == "add" {
				if len(args) > 1 && cmd.ArgsLenAtDash() != 1 {
					return errors.New("plugin arguments must follow --")
				}
				return cobra.MinimumNArgs(1)(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return pluginFailure(runPluginOwner(cmd, opts, action, args, scope, executable, asJSON), args[0])
		},
	}
	if action == "status" {
		cmd.Short = "Show a plugin's state, access and run status"
		cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	}
	if action == "configure" {
		cmd.Flags().StringVar(&scope, "scope", "", "all: standard access (status, receive) applies to every live session; none: to no session")
	}
	if action == "add" {
		cmd.Flags().StringVar(&executable, "exec", "", "absolute executable; arguments after -- are literal and visible in process listings")
	}
	return cmd
}

// pluginDone prints one plain line after a successful owner command.
func pluginDone(cmd *cobra.Command, err error, format string, args ...any) error {
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), format+"\n", args...)
	return err
}

// printPluginStatus prints the status of one plugin: in words, or with --json as
// the JSON object. A plugin that is not installed exits 1 in both modes; with
// --json the object is still printed first.
func printPluginStatus(cmd *cobra.Command, store bus.Store, name string, asJSON bool, target *loginItemTarget) error {
	status, err := pluginfeed.NewPluginFeed(store, name).PluginStatus()
	if err != nil {
		return err
	}
	value := pluginStatusFor(cmd, store.Dir(), name, status, target)
	if asJSON {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(value); err != nil {
			return err
		}
		if status.ID == "" {
			return errReported
		}
		return nil
	}
	if status.ID == "" {
		return pluginFailure(fmt.Errorf("plugin %s is not installed", strconv.QuoteToASCII(name)), name)
	}
	return writePluginStatusWords(cmd.OutOrStdout(), value)
}

func runPluginOwner(cmd *cobra.Command, opts *commandOptions, action string, args []string, scope, executable string, asJSON bool) error {
	if action == "configure" && scope == "all" && !pluginAccessTerminal(cmd.InOrStdin()) {
		return failure("access can only be changed in your own terminal.", "run zalki plugins configure "+plainText(args[0])+" --scope all there.", nil)
	}
	service, err := opts.service()
	if err != nil {
		return err
	}
	feed, name := pluginfeed.NewPluginFeed(service.Store, args[0]), plainText(args[0])
	switch action {
	case "add":
		if executable == "" {
			return failure("plugins add needs --exec with an absolute path.", "zalki plugins add NAME --exec /path/to/program, or zalki plugins install FOLDER.", nil)
		}
		return pluginDone(cmd, feed.AddExternalPlugin(executable, args[1:]), "Done: added %s. It is disabled and has no access yet.\nNext: zalki plugins grant %s --status --receive, then zalki plugins enable %s.", name, name, name)
	case "remove":
		if err := removePluginOwner(cmd, feed, name); err != nil {
			return err
		}
		return retireLoginItem(cmd, opts, service.Store)
	case "configure":
		return configurePluginOwner(cmd, feed, name, scope)
	case "enable":
		return enablePluginOwner(cmd, feed, service.Store.Dir(), args[0], name, newLoginItemTarget(opts, service.Store.Dir()))
	case "disable":
		if err := disablePluginOwner(cmd, feed, name); err != nil {
			return err
		}
		// Also when the plugin was already disabled: the login item may be left over.
		return retireLoginItem(cmd, opts, service.Store)
	default:
		return printPluginStatus(cmd, service.Store, args[0], asJSON, newLoginItemTarget(opts, service.Store.Dir()))
	}
}

// retireLoginItem removes the login item after a plugin was removed or disabled,
// when that is the default installation's item and no enabled plugin is left.
func retireLoginItem(cmd *cobra.Command, opts *commandOptions, store bus.Store) error {
	if target := newLoginItemTarget(opts, store.Dir()); target != nil {
		return target.retire(cmd, store)
	}
	return nil
}

func removePluginOwner(cmd *cobra.Command, feed pluginfeed.PluginFeed, name string) error {
	before, err := feed.PluginStatus()
	if err != nil && !errors.Is(err, pluginfeed.ErrPluginRecordUnreadable) {
		return err
	}
	err = feed.RemovePlugin()
	if before.ID == "" && (err == nil || errors.Is(err, os.ErrNotExist)) {
		// Leftover files of a failed install are still cleaned up above.
		return pluginDone(cmd, nil, "Nothing to remove: %s is not installed.", name)
	}
	if before.Enabled {
		return pluginDone(cmd, err, "Done: disabled and removed %s.", name)
	}
	return pluginDone(cmd, err, "Done: removed %s.", name)
}

// disablePluginOwner disables the plugin, or says that it already is.
func disablePluginOwner(cmd *cobra.Command, feed pluginfeed.PluginFeed, name string) error {
	if before, err := feed.PluginStatus(); err == nil && before.ID != "" && !before.Enabled {
		return pluginDone(cmd, nil, "%s is already disabled.", name)
	}
	return pluginDone(cmd, feed.EnablePluginFeed(false), "Done: disabled %s.", name)
}

func configurePluginOwner(cmd *cobra.Command, feed pluginfeed.PluginFeed, name, scope string) error {
	before, err := feed.PluginStatus()
	if err != nil {
		return err
	}
	err = feed.ConfigurePluginScope(scope)
	if before.Enabled {
		return pluginAccessRecorded(cmd, err, name)
	}
	return pluginDone(cmd, err, "Done: %s now has scope %s.", name, plainText(scope))
}

// Owner lines of a direct enable.
const (
	enabledLine             = "Done: enabled %s."
	alreadyEnabledLine      = "%s is already enabled."
	enabledResetUnconfirmed = "enabled %s, but clearing its crash limit could not be confirmed."
)

// enablePluginOwner enables the plugin. A confirmed disabled->enabled change
// of the same installation also writes a restart request, which clears its
// crash limit, as zalki plugins restart does. An enable that was already
// true writes none. A failed request after a good enable is a partial
// success (exit 1): the request may even be on disk, so the line says only
// that clearing could not be confirmed.
func enablePluginOwner(cmd *cobra.Command, feed pluginfeed.PluginFeed, state, raw, name string, target *loginItemTarget) error {
	before, err := feed.PluginStatus()
	if err != nil {
		return pluginDone(cmd, feed.EnablePluginFeed(true), enabledLine, name)
	}
	if err := feed.EnablePluginFeed(true); err != nil {
		return err
	}
	if before.Enabled {
		return pluginDone(cmd, nil, alreadyEnabledLine, name)
	}
	after, err := feed.PluginStatus()
	if err == nil && (!after.Enabled || after.ID == "" || after.ID != before.ID) {
		err = errors.New("the enabled installation was not confirmed")
	}
	if err == nil {
		err = requestRestart(state, raw, after, time.Now())
	}
	if err != nil {
		return failure(fmt.Sprintf(enabledResetUnconfirmed, name), "zalki plugins restart "+name+".", err)
	}
	// A confirmed change: an idle supervisor has exited, so wake it.
	// Without a login item (a custom state) the line stays as it was.
	if result := wakeSupervisor(cmd.Context(), target, state); result != wakeManual {
		return pluginDone(cmd, nil, enabledLine+"\n%s", name, wakeEnableLine(result, name))
	}
	return pluginDone(cmd, nil, enabledLine, name)
}
