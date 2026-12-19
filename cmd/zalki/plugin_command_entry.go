package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/plugins"
)

// addPluginCommandEntry reserves built-ins before looking at installation names.
// Only root flags before the plugin name belong to Zalki; all later argv is literal.
func addPluginCommandEntry(root *cobra.Command, opts *commandOptions, argv []string) {
	prefix := pflag.NewFlagSet("root", pflag.ContinueOnError)
	prefix.SetOutput(io.Discard)
	prefix.AddFlagSet(root.PersistentFlags())
	prefix.SetInterspersed(false)
	if prefix.Parse(argv) != nil || len(prefix.Args()) == 0 {
		return
	}
	name := prefix.Args()[0]
	if rootCommandReserved(root, name) {
		return
	}
	paths, err := opts.resolvedPaths()
	if err != nil {
		return
	}
	files, err := pluginRecordFiles(bus.StoreAt(paths.StateDir.Value))
	if err != nil {
		return
	}
	for _, file := range files {
		if file.name == name {
			root.AddCommand(newPluginCommandEntry(opts, name, slices.Clone(prefix.Args()[1:])))
			return
		}
	}
}

func rootCommandReserved(root *cobra.Command, name string) bool {
	if name == "help" || name == "completion" {
		return true
	}
	command, _, err := root.Find([]string{name})
	return err == nil && command != root
}

func newPluginCommandEntry(opts *commandOptions, name string, argv []string) *cobra.Command {
	return &cobra.Command{
		Use: name, Hidden: true, DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Same-user convention only; a terminal is not proof of owner authority.
			if err := refuseIdentifiedChat(opts.registry, os.Getenv("ZALKI_ACTOR"), "ask the owner to run zalki "+name+" in their own terminal"); err != nil {
				return err
			}
			service, err := opts.service()
			if err != nil {
				return err
			}
			err = plugins.RunOwnerCommand(cmd.Context(), service.Store, name, argv, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr(), func(process *os.Process) error { return cancelOwnerCommand(cmd.Context(), process) })
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return &ownerCommandError{code: pluginOwnerExitCode(exit)}
			}
			return err
		},
	}
}

// The child already used the terminal streams. Preserve its status without
// printing a second failure line or changing other commands' exit policies.
type ownerCommandError struct{ code int }

func (e *ownerCommandError) Error() string {
	return fmt.Sprintf("plugin command exited with status %d", e.code)
}
func (*ownerCommandError) Unwrap() error { return errReported }
