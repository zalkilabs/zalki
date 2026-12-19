package main

import (
	"github.com/spf13/cobra"
	"slices"
	"testing"
)

func TestPluginCommandEntryReservesAliasOnArgumentError(t *testing.T) {
	store, _ := ownerEntryFixture(t, "reserved", "printf 'MUST NOT RUN\n'\n")
	argv := []string{"--state", store.Dir(), "--log-level", "off", "reserved", "extra"}
	root := newRootCommand(t.TempDir())
	builtin := root.Commands()[0]
	builtin.Aliases = append(builtin.Aliases, "reserved")
	opts := newCommandOptions(t.TempDir())
	opts.root = root
	addPluginCommandEntry(root, opts, argv)
	if slices.ContainsFunc(root.Commands(), func(c *cobra.Command) bool { return c.Name() == "reserved" }) {
		t.Fatal("alias got a plugin entry")
	}
}
