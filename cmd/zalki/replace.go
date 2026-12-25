package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/ownergate"
)

func newReplaceCommand(opts *commandOptions) *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "replace OLD-ID NEW-ID",
		Short: "Point the address of a chat to a new chat",
		Long: "zalki replace OLD-ID NEW-ID retires the address OLD-ID. Agents that send to it are told where to send instead. A name that OLD-ID had reaches NEW-ID.\n" +
			"With --name NAME, the name NAME reaches NEW-ID.\n" +
			"The change asks you to type y in your own terminal.",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := opts.service()
			if err != nil {
				return err
			}
			plan, err := service.Store.PlanReplace(args[0], args[1], name)
			return changeReplacement(cmd, service.Store, plan, err)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "the name that reaches the new chat")
	return cmd
}

// replacePort is what the replace command needs from the store.
type replacePort interface {
	CommitReplace(plan bus.ReplacePlan, proof string) error
}

var _ replacePort = bus.Store{}

// changeReplacement shows the plan, asks the owner and commits it.
func changeReplacement(cmd *cobra.Command, store replacePort, plan bus.ReplacePlan, planErr error) error {
	if planErr != nil {
		return planErr
	}
	out := cmd.OutOrStdout()
	if plan.Done {
		// The record is there. The same command finishes what a crash left undone,
		// and asks nothing: the owner already said yes when the record was written.
		if err := store.CommitReplace(plan, ""); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Already done.")
		return err
	}
	method, err := newOwnerGate().Confirm(cmd.Context(), replaceRequest(plan, ownerHome()))
	switch {
	case errors.Is(err, ownergate.ErrDeclined):
		_, _ = fmt.Fprintln(out, "Nothing changed.")
		return errReported
	case errors.Is(err, ownergate.ErrNoTerminal):
		return errors.New(needTerminalText)
	case err != nil:
		return err
	}
	if err := store.CommitReplace(plan, method); err != nil {
		return err
	}
	if plan.Name != "" {
		_, err = fmt.Fprintf(out, "Done. %q reaches %s.\n", plainText(plan.Name), plainText(plan.New.ID))
		return err
	}
	_, err = fmt.Fprintf(out, "Done. %s is replaced by %s.\n", plainText(plan.Old.ID), plainText(plan.New.ID))
	return err
}

// replaceRequest is what the owner sees: both chats with their full IDs, and the question.
func replaceRequest(plan bus.ReplacePlan, home string) ownergate.Request {
	question := "Retire the old address? [y/N]"
	reason := fmt.Sprintf("Replace %s with %s", plainText(plan.Old.ID), plainText(plan.New.ID))
	if plan.Name != "" {
		question = fmt.Sprintf("Route %q to the new chat and retire the old address? [y/N]", plainText(plan.Name))
	}
	return ownergate.Request{
		Screen:   []string{replaceLine("Old", plan.Old, home), replaceLine("New", plan.New, home)},
		Question: question,
		Reason:   reason,
	}
}

func replaceLine(label string, chat bus.ReplaceChat, home string) string {
	return label + "  " + plainText(chat.ID) + "  " + plainText(chat.Kind) + "  " + orDash(plainText(bus.ShortFolder(chat.CWD, home))) +
		"  " + orDash(plainText(chat.Name)) + "  " + plainText(chat.State)
}
