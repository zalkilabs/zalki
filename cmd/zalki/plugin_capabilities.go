package main

import (
	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func newPluginCapabilityCommand(opts *commandOptions, action string) *cobra.Command {
	var access pluginfeed.PluginAccess
	cmd := &cobra.Command{
		Use: action + " NAME", Short: "Manage a plugin's access", Args: cobra.ExactArgs(1),
		Long: "Grant replaces all access; an enabled plugin gets a new launch binding; what is not named is denied. --status and --receive are standard access: they apply to every live session when the scope is all (zalki plugins configure NAME --scope all). With --receive, sessions may message the plugin at plugin:UUID, and it may answer each message (at most 8 answers, within 24 hours). --send and --read are extended access for exact sessions only. --requester-profile is a separate owner grant, requires --receive, and exposes only the registered sender profile of an unconsumed request to this plugin. Revoke removes all access and disables the plugin.",
		RunE: func(cmd *cobra.Command, args []string) error {
			return pluginFailure(runPluginCapability(cmd, opts, action, args[0], access), args[0])
		},
	}
	if action == "grant" {
		cmd.Flags().BoolVar(&access.Status, "status", false, "see state and message status of sessions in scope (no text)")
		cmd.Flags().BoolVar(&access.Receive, "receive", false, "sessions in scope may message this plugin, and it may answer them")
		cmd.Flags().BoolVar(&access.RequesterProfile, "requester-profile", false, "read the registered sender profile of an own unconsumed request (requires --receive)")
		cmd.Flags().StringArrayVar(&access.Read, "read", nil, "exact session whose received messages it may read, from any sender (repeat)")
		cmd.Flags().StringArrayVar(&access.Send, "send", nil, "exact native session it may send messages to unasked, as this plugin (repeat)")
	}
	return cmd
}

func runPluginCapability(cmd *cobra.Command, opts *commandOptions, action, raw string, access pluginfeed.PluginAccess) error {
	if action == "grant" {
		if err := checkPluginGrantOwner(cmd, opts, raw, access.RequesterProfile); err != nil {
			return err
		}
	}
	service, err := opts.service()
	if err != nil {
		return err
	}
	feed, name := pluginfeed.NewPluginFeed(service.Store, raw), plainText(raw)
	if action == "revoke" {
		return pluginDone(cmd, feed.RevokePluginAccess(), "Done: removed all access of %s. It is disabled now.", name)
	}
	before, err := feed.PluginStatus()
	if err != nil {
		return err
	}
	err = feed.GrantPluginAccess(access)
	if before.Enabled {
		return pluginAccessRecorded(cmd, err, name)
	}
	return pluginDone(cmd, err, "Done: recorded the access of %s.", name)
}
