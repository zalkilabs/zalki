package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/config"
)

const codexQueueFallbackExposure = "Enabling queue fallback passes the full message envelope in process arguments, visible to other local users through ps and other local process inspection (normally up to 30 seconds)."

func (opts *commandOptions) configInputs() config.Inputs {
	flags := map[string]string{}
	for _, name := range []string{"config", "state", "log-level", "log-file"} {
		flag := opts.root.PersistentFlags().Lookup(name)
		if flag.Changed {
			flags[name] = flag.Value.String()
		}
	}
	// Absolute selections still work if the former cwd has been removed.
	cwd, _ := os.Getwd()
	return config.Inputs{Home: opts.home, Cwd: cwd, Flags: flags}
}

func (opts *commandOptions) loadConfig() error {
	if opts.snapshot != nil {
		return nil
	}
	snapshot, err := config.Load(opts.configInputs())
	if err != nil {
		return err
	}
	opts.snapshot = &snapshot
	return nil
}

func (opts *commandOptions) resolvedPaths() (config.Paths, error) {
	if opts.snapshot != nil {
		return opts.snapshot.Paths, nil
	}
	return config.ResolvePaths(opts.configInputs())
}

func newConfigCommand(opts *commandOptions) *cobra.Command {
	group := &cobra.Command{
		Use: "config", Short: "Inspect or edit private JSON settings and resolved paths",
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			opts.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			return nil
		},
	}
	group.AddCommand(&cobra.Command{
		Use: "path", Short: "Print the selected config filename", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := config.ResolvePaths(opts.configInputs())
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), paths.ConfigFile.Value)
			return err
		},
	}, newConfigShowCommand(opts))
	group.AddCommand(newConfigEditCommand(opts, false), newConfigEditCommand(opts, true))
	return group
}

func newConfigShowCommand(opts *commandOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "show", Short: "Print resolved settings with their sources", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.loadConfig(); err != nil {
				return configFailure(err, false)
			}
			output := configOutput(*opts.snapshot)
			if !asJSON {
				return printConfigShow(cmd, output)
			}
			encoder := json.NewEncoder(cmd.OutOrStdout())
			encoder.SetIndent("", "  ")
			return encoder.Encode(output)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	return cmd
}

type configShowOutput struct {
	Paths struct {
		ConfigFile config.Value[string] `json:"config_file"`
		StateDir   config.Value[string] `json:"state_dir"`
	} `json:"paths"`
	FileExists bool `json:"file_exists"`
	Settings   struct {
		Antigravity struct {
			IdleWake config.Value[bool] `json:"idle_wake"`
		} `json:"antigravity"`
		Codex struct {
			AllowQueueFallback    config.Value[bool]   `json:"allow_queue_fallback"`
			QueueFallbackExposure string               `json:"queue_fallback_exposure"`
			DaemonRestartWait     config.Value[string] `json:"daemon_restart_wait"`
			DaemonCheckWait       config.Value[string] `json:"daemon_check_wait"`
		} `json:"codex"`
		Messages struct {
			MaxBodyBytes     config.Value[int]    `json:"max_body_bytes"`
			UnconfirmedAfter config.Value[string] `json:"unconfirmed_after"`
		} `json:"messages"`
		Logging struct {
			Level config.Value[string] `json:"level"`
			File  config.Value[string] `json:"file"`
		} `json:"logging"`
		Prune struct {
			RetiredOlderThan config.Value[string] `json:"retired_older_than"`
		} `json:"prune"`
		List struct {
			HideIdleAfter config.Value[string] `json:"hide_idle_after"`
		} `json:"list"`
		Sessions struct {
			BusyStaleAfter       config.Value[string] `json:"busy_stale_after"`
			InactiveWarningAfter config.Value[string] `json:"inactive_warning_after"`
		} `json:"sessions"`
		Wakes struct {
			PerPairPerHour     config.Value[int] `json:"per_pair_per_hour"`
			PerReceiverPerHour config.Value[int] `json:"per_receiver_per_hour"`
		} `json:"wakes"`
	} `json:"settings"`
}

func configOutput(snapshot config.Snapshot) configShowOutput {
	var output configShowOutput
	output.Paths.ConfigFile = snapshot.Paths.ConfigFile
	output.Paths.StateDir = snapshot.Paths.StateDir
	output.FileExists = snapshot.FileExists
	output.Settings.Antigravity.IdleWake = snapshot.Settings.AntigravityIdleWake
	output.Settings.Codex.AllowQueueFallback = snapshot.Settings.CodexAllowQueueFallback
	output.Settings.Codex.QueueFallbackExposure = codexQueueFallbackExposure
	output.Settings.Codex.DaemonRestartWait = durationValue(snapshot.Settings.CodexDaemonRestartWait)
	output.Settings.Codex.DaemonCheckWait = durationValue(snapshot.Settings.CodexDaemonCheckWait)
	output.Settings.Messages.MaxBodyBytes = snapshot.Settings.MaxBodyBytes
	output.Settings.Messages.UnconfirmedAfter = durationValue(snapshot.Settings.UnconfirmedAfter)
	output.Settings.Logging.Level = snapshot.Settings.LogLevel
	output.Settings.Logging.File = snapshot.Settings.LogFile
	output.Settings.Prune.RetiredOlderThan = durationValue(snapshot.Settings.RetiredOlderThan)
	output.Settings.List.HideIdleAfter = durationValue(snapshot.Settings.HideIdleAfter)
	output.Settings.Sessions.BusyStaleAfter = durationValue(snapshot.Settings.BusyStaleAfter)
	output.Settings.Sessions.InactiveWarningAfter = durationValue(snapshot.Settings.InactiveWarningAfter)
	output.Settings.Wakes.PerPairPerHour = snapshot.Settings.WakesPerPair
	output.Settings.Wakes.PerReceiverPerHour = snapshot.Settings.WakesPerReceiver
	return output
}

// durationValue shows a duration setting as text.
func durationValue(value config.Value[time.Duration]) config.Value[string] {
	return config.Value[string]{Value: value.Value.String(), Source: value.Source, Origin: value.Origin}
}
