// Package main provides the zalki CLI and composes native adapters, the core
// message journal, plugin state and plugin process hosts. It owns install
// prompts and orchestration; plugin build and commit live in internal packages.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/buildinfo"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/install"
	"github.com/zalkilabs/zalki/internal/logging"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

type commandOptions struct {
	root       *cobra.Command
	home       string
	state      string
	configFile string
	logLevel   string
	logFile    string
	logger     *slog.Logger
	registry   *agent.Registry
	// A nil factory retains an explicitly injected registry in tests/fixtures.
	registryFactory func(config.Snapshot) *agent.Registry
	snapshot        *config.Snapshot
}

func newCommandOptions(home string) *commandOptions {
	return &commandOptions{home: home, registry: adapters.Builtin(), registryFactory: func(snapshot config.Snapshot) *agent.Registry {
		settings := snapshot.Settings
		return adapters.BuiltinWith(adapters.Settings{
			CodexAllowQueueFallback: settings.CodexAllowQueueFallback.Value, AntigravityIdleWake: settings.AntigravityIdleWake.Value,
			Grok: configuredGrok(home, snapshot), ConfigFile: snapshot.Paths.ConfigFile.Value, ClientVersion: buildinfo.Version,
		})
	}}
}

// A fresh command tree keeps flags and IO local to each invocation.
func newRootCommand(home string, argv ...string) *cobra.Command {
	opts := newCommandOptions(home)
	root := &cobra.Command{
		Use:           "zalki",
		Short:         "Local messaging between AI coding sessions",
		Version:       bus.BuildVersion(),
		SilenceErrors: true, // main reports each failure once on stderr.
		SilenceUsage:  true, // Runtime errors must not produce protocol output.
	}
	root.SetVersionTemplate("{{.Version}}\n")
	opts.root = root
	root.PersistentPreRunE = func(cmd *cobra.Command, _ []string) error {
		if err := opts.loadConfig(); err != nil && cmd.Name() != "version" {
			return err
		}
		return opts.initLogger(cmd)
	}
	root.PersistentFlags().StringVar(&opts.configFile, "config", "", "JSON settings file (ZALKI_CONFIG; default XDG_CONFIG_HOME/zalki/config.json or ~/.config/zalki/config.json)")
	root.PersistentFlags().StringVar(&opts.state, "state", "", "shared private registry directory (ZALKI_STATE; default XDG_STATE_HOME/zalki or ~/.local/state/zalki)")
	level := os.Getenv("ZALKI_LOG_LEVEL")
	if level == "" {
		level = "info"
	}
	root.PersistentFlags().StringVar(&opts.logLevel, "log-level", level, "diagnostic level: debug, info, warn, error, off (ZALKI_LOG_LEVEL)")
	root.PersistentFlags().StringVar(&opts.logFile, "log-file", os.Getenv("ZALKI_LOG_FILE"), "private JSON log file; default STATE/logs/zalki.jsonl, - for stderr (ZALKI_LOG_FILE)")
	root.AddCommand(
		newConfigCommand(opts),
		newMCPCommand(opts), newHookCommand(opts), newCursorListenCommand(opts), newAgyListenCommand(opts),
		newSendCommand(opts), newListCommand(opts), newDoctorCommand(opts),
		newPruneCommand(opts), newSetupCommand(opts), newInstallCommand(opts),
		newUpgradeCommand(opts), newUninstallCommand(opts),
		newPluginCommand(opts), newNameCommand(opts), newReplaceCommand(opts),
		&cobra.Command{
			Use: "version", Short: "Print the zalki build version", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), bus.BuildVersion())
				return err
			},
		},
	)
	addGrokListen(root, opts)
	addPluginCommandEntry(root, opts, argv)
	observeCommands(root, opts)
	return root
}

// initLogger opens the diagnostic log selected by --log-file and --log-level,
// defaulting to a private file in the state directory.
func (opts *commandOptions) initLogger(cmd *cobra.Command) error {
	paths, err := opts.resolvedPaths()
	if err != nil {
		return err
	}
	cfg, err := opts.loggerConfig(paths)
	if err != nil {
		return err
	}
	declare := installDeclarations(opts.registry, paths.ConfigFile.Value)
	if cmd.Name() == "uninstall" || logPathUnreachable(cfg.File) {
		declare = nil
	}
	if err := install.CheckLogFile(declare, cfg.File, paths.StateDir.Value, opts.home); err != nil {
		return err
	}
	logger, err := logging.New(cfg, logFallback(cmd, cfg.File))
	if err != nil {
		return err
	}
	opts.logger = logger.With("app", "zalki", "version", bus.BuildVersion(), "pid", os.Getpid(), "component", cmd.Name())
	return nil
}

// logFallback is where events go when the log file cannot be written. A client or
// its model reads what a hook or a wake helper prints, at every call, so those
// drop them. Doctor names an unusable state folder or custom log path.
func logFallback(cmd *cobra.Command, file string) io.Writer {
	switch cmd.Name() {
	case "hook", "cursor-listen", "grok-listen", "agy-listen":
		if file != "-" {
			return io.Discard
		}
	}
	return cmd.ErrOrStderr()
}

func (opts *commandOptions) loggerConfig(paths config.Paths) (logging.Config, error) {
	level, path := opts.logLevel, opts.logFile
	fromState := path == ""
	if opts.snapshot != nil {
		level = opts.snapshot.Settings.LogLevel.Value
		path = opts.snapshot.Settings.LogFile.Value
		fromState = opts.snapshot.Settings.LogFileFromState
	}
	var maxBytes, backups int
	if opts.snapshot != nil {
		maxBytes, backups = opts.snapshot.Settings.LogMaxFileBytes.Value, opts.snapshot.Settings.LogOldFiles.Value
	}
	var stateRoot string
	if fromState {
		path = paths.DefaultLogFile
		stateRoot = paths.StateDir.Value
	}
	path, err := absoluteLogPath(path)
	if err != nil {
		return logging.Config{}, err
	}
	if err := checkLogConfigFile(path, paths.ConfigFile.Value); err != nil {
		return logging.Config{}, err
	}
	return logging.Config{Level: level, File: path, ExistingStateDir: stateRoot, MaxFileBytes: int64(maxBytes), OldFiles: backups}, nil
}

func observeCommands(root *cobra.Command, opts *commandOptions) {
	for _, cmd := range root.Commands() {
		observeCommands(cmd, opts)
		if cmd.RunE == nil {
			continue
		}
		run := cmd.RunE
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			started := time.Now()
			opts.logger.DebugContext(cmd.Context(), "command.started")
			err := run(cmd, args)
			attrs := []any{"duration_ms", time.Since(started).Milliseconds()}
			if err != nil {
				attrs = append(attrs, "error_code", model.ErrorCodeOf(err), "error_kind", logging.ErrorKind(err))
				var reasoned interface{ LogReason() string }
				if errors.As(err, &reasoned) {
					attrs = append(attrs, "reason", reasoned.LogReason())
				}
				opts.logger.ErrorContext(cmd.Context(), "command.failed", attrs...)
			} else {
				level := slog.LevelDebug
				apply, _ := cmd.Flags().GetBool("apply")
				if apply {
					level = slog.LevelInfo
				}
				opts.logger.Log(cmd.Context(), level, "command.completed", attrs...)
			}
			return err
		}
	}
}

func (opts *commandOptions) service() (*bus.Service, error) {
	if err := opts.loadConfig(); err != nil {
		return nil, err
	}
	registry := opts.registry
	if opts.registryFactory != nil {
		registry = opts.registryFactory(*opts.snapshot)
	}
	store, err := bus.NewStore(opts.snapshot.Paths.StateDir.Value, registry, opts.logger,
		bus.WithMaxBodyBytes(opts.snapshot.Settings.MaxBodyBytes.Value),
		bus.WithSessionLimits(bus.SessionLimits{
			BusyStaleAfter:       opts.snapshot.Settings.BusyStaleAfter.Value,
			InactiveWarningAfter: opts.snapshot.Settings.InactiveWarningAfter.Value,
			HideIdleAfter:        opts.snapshot.Settings.HideIdleAfter.Value,
		}),
		bus.WithUnconfirmedAfter(opts.snapshot.Settings.UnconfirmedAfter.Value),
		bus.WithWakeLimits(opts.snapshot.Settings.WakesPerPair.Value, opts.snapshot.Settings.WakesPerReceiver.Value),
		bus.WithSendLimits(model.FloodLimits{PairPerHour: opts.snapshot.Settings.SendsPerPair.Value, InboundPerHour: opts.snapshot.Settings.SendsPerReceiver.Value, NameKeys: true}),
		bus.WithWatchTTL(opts.snapshot.Settings.WatchExpireAfter.Value),
		bus.WithConfigFile(opts.snapshot.Paths.ConfigFile.Value),
		bus.WithPluginDelivery(pluginfeed.CheckPluginDelivery))
	if err != nil {
		return nil, err
	}
	return &bus.Service{Store: store, PluginInbox: pluginfeed.AdmitPluginInbox, PluginStartup: pluginfeed.SessionPluginStartup}, nil
}

func encodeOutput(cmd *cobra.Command, value any) error {
	return json.NewEncoder(cmd.OutOrStdout()).Encode(value)
}
