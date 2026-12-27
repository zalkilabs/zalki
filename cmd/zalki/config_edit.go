package main

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/config"
)

func newConfigEditCommand(opts *commandOptions, unset bool) *cobra.Command {
	verb, usage, arity := "set", "set KEY VALUE", 2
	if unset {
		verb, usage, arity = "unset", "unset KEY", 1
	}
	var asJSON bool
	cmd := &cobra.Command{
		Use: usage, Short: verb + " one private JSON setting; print its effective value and source",
		Long: "Edit one supported JSON setting atomically. String values are literal shell arguments. " +
			"Boolean and integer values use JSON syntax. Existing client commands keep their pinned --config path. " +
			"Value changes need no reinstall; restart or reconnect running clients to load a new snapshot. " +
			"After selecting another config path, refresh client commands with upgrade --config-only. " +
			"wakes.per_pair_per_hour (default 20) is on by default; wakes.per_receiver_per_hour (default 0) is off by default " +
			"and is meant for a user who wants to protect one busy chat. 0 turns a limit off. " +
			"codex.daemon_restart_wait (default 7m) and codex.daemon_check_wait (default 15s) bound the restart of " +
			"Codex's background server that upgrade may offer. " +
			"antigravity.wakes_per_hour (default 20) is one more limit, for the Antigravity wake helper of each chat; " +
			"it applies when the helper next starts. antigravity.helper_start_wait (default 20s) is how long the start of that helper waits for it. " +
			"sends.per_pair_per_hour (default 120) and sends.per_receiver_per_hour (default 400) are the hourly message limits; the owner may raise them up to 600. Agents must not change these settings.",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != arity {
				return failure(fmt.Sprintf("config %s needs %s.", verb, editNeeds(unset)), fmt.Sprintf("zalki config %s (zalki config show lists the keys).", usage), nil)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var value *string
			if !unset {
				value = &args[1]
			}
			var before configEditResult
			if earlier, err := config.Load(opts.configInputs()); err == nil {
				before = configEditOutput(earlier, args[0])
			}
			snapshot, err := config.Update(opts.configInputs(), args[0], value)
			if err != nil {
				return configFailure(err, true)
			}
			after := configEditOutput(snapshot, args[0])
			switch {
			case asJSON:
				return encodeOutput(cmd, after)
			case unset:
				return printConfigUnset(cmd.OutOrStdout(), before, after)
			}
			return printConfigSet(cmd.OutOrStdout(), cmd.ErrOrStderr(), before, after, args[1])
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp)
	return cmd
}

// editNeeds says what config set or unset has to be given.
func editNeeds(unset bool) string {
	if unset {
		return "a key"
	}
	return "a key and a value"
}

type configEditResult struct {
	Key      string `json:"key"`
	Value    any    `json:"value"`
	Source   string `json:"source"`
	Origin   string `json:"origin"`
	Exposure string `json:"exposure,omitempty"`
}

func configEditOutput(snapshot config.Snapshot, key string) configEditResult {
	output := configOutput(snapshot)
	result := configEditResult{Key: key}
	switch key {
	case "antigravity.idle_wake":
		result = editResult(key, output.Settings.Antigravity.IdleWake)
	case "codex.allow_queue_fallback":
		result = editResult(key, output.Settings.Codex.AllowQueueFallback)
		result.Exposure = codexQueueFallbackExposure
	case "codex.daemon_restart_wait":
		result = editResult(key, output.Settings.Codex.DaemonRestartWait)
	case "codex.daemon_check_wait":
		result = editResult(key, output.Settings.Codex.DaemonCheckWait)
	case "messages.max_body_bytes":
		result = editResult(key, output.Settings.Messages.MaxBodyBytes)
	case "messages.unconfirmed_after":
		result = editResult(key, output.Settings.Messages.UnconfirmedAfter)
	case "logging.level":
		result = editResult(key, output.Settings.Logging.Level)
	case "logging.file":
		result = editResult(key, output.Settings.Logging.File)
	case "prune.retired_older_than":
		result = editResult(key, output.Settings.Prune.RetiredOlderThan)
	case "list.hide_idle_after":
		result = editResult(key, output.Settings.List.HideIdleAfter)
	case "sessions.busy_stale_after":
		result = editResult(key, output.Settings.Sessions.BusyStaleAfter)
	case "sessions.inactive_warning_after":
		result = editResult(key, output.Settings.Sessions.InactiveWarningAfter)
	case "wakes.per_pair_per_hour":
		result = editResult(key, output.Settings.Wakes.PerPairPerHour)
	case "wakes.per_receiver_per_hour":
		result = editResult(key, output.Settings.Wakes.PerReceiverPerHour)
	default:
		result = limitEditResult(output, result)
	}
	return result
}

// limitEditResult fills the result for the keys that bound a limit.
func limitEditResult(output configShowOutput, result configEditResult) configEditResult {
	key := result.Key
	switch key {
	case "antigravity.helper_start_wait":
		return editResult(key, output.Settings.Antigravity.HelperStartWait)
	case "antigravity.wakes_per_hour":
		return editResult(key, output.Settings.Antigravity.WakesPerHour)
	case "logging.max_file_bytes":
		return editResult(key, output.Settings.Logging.MaxFileBytes)
	case "logging.old_files":
		return editResult(key, output.Settings.Logging.OldFiles)
	case "plugins.feed_write_timeout":
		return editResult(key, output.Settings.Plugins.FeedWriteTimeout)
	case "plugins.install_timeout":
		return editResult(key, output.Settings.Plugins.InstallTimeout)
	case "sends.per_pair_per_hour":
		return editResult(key, output.Settings.Sends.PerPairPerHour)
	case "sends.per_receiver_per_hour":
		return editResult(key, output.Settings.Sends.PerReceiverPerHour)
	case "watches.expire_after":
		return editResult(key, output.Settings.Watches.ExpireAfter)
	}
	return result
}

func editResult[T any](key string, value config.Value[T]) configEditResult {
	return configEditResult{Key: key, Value: value.Value, Source: value.Source, Origin: value.Origin}
}
