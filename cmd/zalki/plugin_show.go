package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
	"github.com/zalkilabs/zalki/internal/pluginui"
)

func newPluginShowCommand(opts *commandOptions) *cobra.Command {
	var details, asJSON bool
	cmd := &cobra.Command{
		Use: "show NAME", Short: "Show retained installation facts and current access", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := opts.service()
			if err != nil {
				return err
			}
			status, err := pluginStatusForDisplay(service.Store, args[0])
			if err != nil {
				return pluginFailure(err, args[0])
			}
			if asJSON {
				return encodeOutput(cmd, pluginStatusFor(cmd, service.Store.Dir(), args[0], status, newLoginItemTarget(opts, service.Store.Dir())))
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.Join(pluginShowLines(service.Store, status, details), "\n"))
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, jsonFlagHelp+"; the same object as plugins status --json, --details is ignored")
	cmd.Flags().BoolVar(&details, "details", false, "show retained hashes, exact argv and installer evidence; source and purpose are not retained")
	return cmd
}

func pluginShowLines(store bus.Store, status pluginfeed.PluginFeedStatus, details bool) []string {
	title := fmt.Sprintf("Plugin %q (manual installation; identity/version unknown)", status.Name)
	if status.Install != nil {
		title = fmt.Sprintf("Plugin %q (%s %s, author's claim)", status.Name, plainText(status.Install.ID), plainText(status.Install.Version))
	}
	state := "Disabled"
	if status.Enabled {
		view, run, ok := readRunView(store.Dir(), status.Name, status, time.Now())
		state = "Enabled; " + runPhrase(status.Name, view, run, ok)
	}
	lines := []string{title}
	if address := pluginAddress(status); address != "" {
		lines = append(lines, "Address: "+address)
	}
	lines = append(lines,
		state,
		updateStartHint(status.Name, status.Enabled, ""),
		"Standard: "+pluginStandardText(status.Access),
		"Scope: "+pluginScopeText(status.Scope)+"; "+pluginEligibleSnapshot(store, status),
		"SEND: "+pluginui.ExactTargets(status.Access.Send),
		"READ: "+pluginui.ExactTargets(status.Access.Read),
		"Installed by: "+pluginInstallerText(status.Install),
	)
	if status.Access.RequesterProfile {
		lines = append(lines, "Requester profile: granted (own unconsumed requests only)")
	}
	if status.Install != nil {
		lines = append(lines, "Installed at: "+plainText(status.Install.InstalledAt), "Source recorded at install: "+plainText(status.Install.Source))
	}
	lines = append(lines,
		"Purpose: not retained after install.",
		"Staged source copy: not retained after install.",
		"It runs as you, with no sandbox. It can do anything your user can do.")
	if details {
		return append(lines, pluginShowDetails(status)...)
	}
	return append(lines, "Details: zalki plugins show "+status.Name+" --details")
}

// pluginAddress is where sessions send messages to this installation, or ""
// without a valid installation ID.
func pluginAddress(status pluginfeed.PluginFeedStatus) string {
	if !model.IsCanonicalUUID(status.ID) {
		return ""
	}
	return "plugin:" + status.ID
}

// No source folder, retained stage, tool or plugin is opened/executed here.
func pluginShowDetails(status pluginfeed.PluginFeedStatus) []string {
	var lines []string
	if receipt := status.Install; receipt != nil {
		lines = append(lines,
			"API (author's claim): "+plainText(receipt.API),
			"Source tree SHA256: "+receipt.TreeSHA256,
			"Manifest SHA256: "+receipt.ManifestSHA256,
			"Build argv: "+quotedList(receipt.Build),
			"Artifact: "+plainText(receipt.Artifact),
			"Artifact SHA256: "+receipt.ArtifactSHA256,
			"Installer evidence: "+plainText(receipt.InstalledBy),
			"Declared access: "+string(receipt.Access))
		if receipt.Tool != "" {
			lines = append(lines, "Recorded tool: "+plainText(receipt.Tool), "Recorded tool SHA256: "+receipt.ToolSHA256,
				"The recorded tool hash is a change check; the compiler was not pinned.")
		}
	}
	if launch := status.Launch; launch != nil {
		lines = append(lines, "Pinned executable: "+plainText(launch.Executable), "Run argv: "+quotedList(launch.Args), "Launch pin SHA256: "+launch.PinSHA256)
	}
	return append(lines, "Publisher proof: none (local folder)", installWarning)
}
