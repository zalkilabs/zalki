package main

import (
	"errors"
	"os"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/agent"
)

// addGrokListen adds the wake helper command of Grok Build when the registry has that client.
func addGrokListen(root *cobra.Command, opts *commandOptions) {
	if _, err := opts.registry.Lookup("grok"); err != nil {
		return
	}
	root.AddCommand(&cobra.Command{
		Use: "grok-listen START_CODE", Short: "Run the wake helper of a Grok Build chat", Args: cobra.ExactArgs(1), Hidden: true,
		Long: "Run the wake helper of a Grok Build chat as a background command that ends when a message wakes the chat.\nThe chat is named by GROK_SESSION_ID and bound by the start code the chat was given.",
		RunE: func(cmd *cobra.Command, args []string) error {
			chat := os.Getenv("GROK_SESSION_ID")
			if chat == "" {
				return errors.New("this command runs inside a Grok Build chat: GROK_SESSION_ID is not set")
			}
			service, err := opts.service()
			if err != nil {
				return err
			}
			return runGrokListen(cmd, viewOf(service), chat, args[0])
		},
	})
}

func runGrokListen(cmd *cobra.Command, port grokListenPort, chat, startCode string) error {
	lease, err := port.TrackRuntime("grok_listener", "grok:"+chat)
	if err != nil {
		return err
	}
	defer lease.Close() //nolint:errcheck // Stale runtime records can be pruned after shutdown.
	adapter, err := port.Registry().Lookup("grok")
	if err != nil {
		return err
	}
	listener, ok := adapter.(agent.Listener)
	if !ok {
		return errors.New("the Grok Build adapter has no listener")
	}
	// The adapter hands the chat and the start code through as "actor" and "key": here the actor is the
	// chat's own conversation id and the key is the start code, and the lease is taken by that pair.
	acquire := func(chat, startCode string) (agent.ListenerHandle, error) {
		lease, err := port.AcquireListenerLeaseByNonce("grok", chat, startCode)
		if err != nil {
			return nil, err
		}
		return lease, nil
	}
	return listener.Listen(cmd.Context(), acquire, chat, startCode, cmd.OutOrStdout())
}
