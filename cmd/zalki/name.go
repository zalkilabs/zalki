package main

import (
	"errors"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/ownergate"
)

// needTerminalText is what the owner reads when there is no terminal to ask at.
const needTerminalText = "Run this in your own terminal."

// ownerHome is the owner's home folder, used to shorten the folders on a screen.
func ownerHome() string {
	home, _ := os.UserHomeDir()
	return home
}

// newOwnerGate is how a command asks the owner. Tests replace it.
var newOwnerGate = func() ownergate.Gate { return ownergate.Terminal{} }

func newNameCommand(opts *commandOptions) *cobra.Command {
	var remove string
	cmd := &cobra.Command{
		Use:   "name [ID NAME]",
		Short: "Give a chat a name that you own, or list or remove these names",
		Long: "zalki name ID NAME gives the chat ID a name. Agents can then send to NAME. The name works next to a name that the chat's client gave it.\n" +
			"zalki name --remove NAME takes the name away. zalki name without arguments lists the names.\n" +
			"Each change asks you to type y in your own terminal.",
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if remove != "" && len(args) > 0 || len(args) == 1 {
				return errors.New("use zalki name ID NAME, or zalki name --remove NAME")
			}
			service, err := opts.service()
			if err != nil {
				return err
			}
			switch {
			case remove != "":
				plan, err := service.Store.PlanNameRemoval(remove)
				return changeName(cmd, service.Store, plan, err)
			case len(args) == 2:
				plan, err := service.Store.PlanName(args[0], args[1])
				return changeName(cmd, service.Store, plan, err)
			}
			return listNames(cmd, service.Store)
		},
	}
	cmd.Flags().StringVar(&remove, "remove", "", "take the name NAME away")
	return cmd
}

// namePort is what the name command needs from the store.
type namePort interface {
	CommitName(plan bus.NamePlan, proof string) error
	OwnerNames() ([]bus.OwnerName, int, error)
}

var _ namePort = bus.Store{}

func listNames(cmd *cobra.Command, store namePort) error {
	names, skipped, err := store.OwnerNames()
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if len(names) == 0 {
		if _, err = fmt.Fprintln(out, "No names."); err != nil {
			return err
		}
	} else {
		table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "NAME\tCHAT")
		for _, n := range names {
			_, _ = fmt.Fprintf(table, "%s\t%s\n", plainText(n.Name), plainText(n.ID))
		}
		if err := table.Flush(); err != nil {
			return err
		}
	}
	if skipped > 0 {
		_, err = fmt.Fprintf(out, "%d name files were not valid and are skipped.\n", skipped)
	}
	return err
}

// changeName shows the plan, asks the owner and commits it.
func changeName(cmd *cobra.Command, store namePort, plan bus.NamePlan, planErr error) error {
	if planErr != nil {
		return planErr
	}
	out := cmd.OutOrStdout()
	if plan.Done {
		_, err := fmt.Fprintln(out, "Already done.")
		return err
	}
	method, err := newOwnerGate().Confirm(cmd.Context(), nameRequest(plan, ownerHome()))
	switch {
	case errors.Is(err, ownergate.ErrDeclined):
		_, _ = fmt.Fprintln(out, "Nothing changed.")
		return errReported
	case errors.Is(err, ownergate.ErrNoTerminal):
		return errors.New(needTerminalText)
	case err != nil:
		return err
	}
	if err := store.CommitName(plan, method); err != nil {
		return err
	}
	if plan.Remove {
		_, err = fmt.Fprintf(out, "Done. %q is removed.\n", plainText(plan.Name))
		return err
	}
	_, err = fmt.Fprintf(out, "Done. %q reaches %s.\n", plainText(plan.Name), plainText(plan.ID))
	return err
}

// nameRequest is what the owner sees: the chat with its full ID, and the question.
func nameRequest(plan bus.NamePlan, home string) ownergate.Request {
	line := "Chat  " + plainText(plan.ID)
	if plan.Gone {
		line += "  not registered"
	} else {
		line += "  " + plainText(plan.Kind) + "  " + orDash(plainText(bus.ShortFolder(plan.CWD, home))) + "  " + plainText(plan.State)
		if plan.ChatName != "" {
			line += "  " + plainText(plan.ChatName)
		}
	}
	question := fmt.Sprintf("Give the name %q to this chat? [y/N]", plainText(plan.Name))
	reason := fmt.Sprintf("Give the name %q to %s", plainText(plan.Name), plainText(plan.ID))
	if plan.Remove {
		question = fmt.Sprintf("Take the name %q away? [y/N]", plainText(plan.Name))
		reason = fmt.Sprintf("Take the name %q away from %s", plainText(plan.Name), plainText(plan.ID))
	}
	return ownergate.Request{Screen: []string{line}, Question: question, Reason: reason}
}
