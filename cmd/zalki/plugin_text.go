package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// The words of the plugin owner commands. A result says "Done: WHAT." or, when
// nothing changed, a plain sentence; a failure says what happened and the one
// next step (see output_style.go). Full details stay in --json.

// pluginFailure turns the errors of the plugin commands that people meet most
// into "Failed: WHAT" and "Next: STEP". name is the plugin name the command was
// given. An error it does not know is returned as it is, and the cause of a
// known one stays reachable with errors.Is and errors.As.
func pluginFailure(err error, name string) error {
	if err == nil {
		return nil
	}
	shown := plainText(name)
	switch {
	case isFeedError(err, model.CodeConflict, "plugin already exists"), isFeedError(err, model.CodeConflict, "plugin already installed; remove it first"):
		return failure("a plugin named "+shown+" already exists.",
			fmt.Sprintf("zalki plugins show %s, or remove it first with zalki plugins remove %s.", shown, shown), err)
	case isFeedError(err, model.CodeInvalidInput, "grant some access first"):
		return failure(shown+" has no access, so it cannot be enabled.",
			fmt.Sprintf("zalki plugins grant %s --status --receive, then enable it again.", shown), err)
	case isFeedError(err, model.CodeNotFound, "add the plugin first"), err.Error() == fmt.Sprintf("plugin %s is not installed", strconv.QuoteToASCII(name)):
		return failure(shown+" is not installed.", "zalki plugins list shows the installed plugins.", err)
	case isFeedError(err, model.CodeInvalidInput, "plugin name must match [a-z][a-z0-9-]{0,31}"):
		return failure(fmt.Sprintf("%q is not a valid plugin name.", shown),
			"use lowercase letters, digits and hyphens, at most 32, starting with a letter.", err)
	case isFeedError(err, model.CodeInvalidInput, "plugin read invalid_input"):
		return failure(fmt.Sprintf("Zalki could not read that message for %s.", shown),
			fmt.Sprintf("check the session and message IDs, and that %s may read that session (zalki plugins show %s).", shown, shown), err)
	}
	return err
}

// isFeedError says whether err is the coded error the plugin feed makes for message.
func isFeedError(err error, code model.ErrorCode, message string) bool {
	return model.ErrorCodeOf(err) == code && err.Error() == string(code)+": "+message
}

// pluginStatusView is what `zalki plugins status` knows about one plugin: the
// feed status, the pin check, the run state and the background item. --json
// prints it as it is; the words are built from the same value.
type pluginStatusView struct {
	pluginfeed.PluginFeedStatus
	PinMatches *bool                `json:"pin_matches,omitempty"`
	PinError   string               `json:"pin_error,omitempty"`
	Run        pluginRunView        `json:"run"`
	Background pluginBackgroundView `json:"background"`

	runState pluginRunState
	runKnown bool
}

// writePluginStatusWords prints the status of a plugin in words.
func writePluginStatusWords(w io.Writer, value pluginStatusView) error {
	name := plainText(value.Name)
	state := "disabled"
	if value.Enabled {
		state = "enabled; " + runPhrase(value.Name, value.Run, value.runState, value.runKnown)
	}
	lines := []string{name + ": " + state + ".", "Access: " + pluginAccessWords(value.PluginFeedStatus) + "."}
	if value.Access.RequesterProfile {
		lines = append(lines, "Requester profile: granted (own unconsumed requests only)")
	}
	if value.PinMatches != nil && !*value.PinMatches {
		lines = append(lines, markText(w, markProblem)+" Its program changed after it was enabled.",
			strings.Repeat(" ", len("[problem]"))+" Next: zalki plugins disable "+name+", then zalki plugins enable "+name+".")
	}
	if value.Background.OperationPending {
		lines = append(lines, markText(w, markNote)+" An earlier change to the background login item did not finish.",
			strings.Repeat(" ", len("[note]"))+"    Next: run zalki install in your own terminal to finish it.")
	}
	lines = append(lines, "Details: zalki plugins show "+name)
	_, err := fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

// pluginAccessWords is the access of a plugin in one phrase, for example
// "status and receive; scope all sessions; send to 2 sessions".
func pluginAccessWords(status pluginfeed.PluginFeedStatus) string {
	var granted []string
	if status.Access.Status {
		granted = append(granted, "status")
	}
	if status.Access.Receive {
		granted = append(granted, "receive")
	}
	text := "none"
	if len(granted) > 0 {
		text = strings.Join(granted, " and ")
	}
	scope := "none"
	if pluginEffectiveScope(status.Scope) == "all" {
		scope = "all sessions"
	}
	text += "; scope " + scope
	if n := len(status.Access.Send); n > 0 {
		text += "; send to " + countOf(n, "session", "sessions")
	}
	if n := len(status.Access.Read); n > 0 {
		text += "; read " + countOf(n, "session", "sessions")
	}
	return text
}

// pluginStatusFor reads everything the status of one plugin shows.
func pluginStatusFor(cmd *cobra.Command, state, name string, status pluginfeed.PluginFeedStatus, target *loginItemTarget) pluginStatusView {
	view, runState, known := readRunView(state, name, status, time.Now())
	background, _ := backgroundView(cmd.Context(), target)
	value := pluginStatusView{PluginFeedStatus: status, Run: view, Background: background, runState: runState, runKnown: known}
	if status.Launch != nil {
		err := status.Launch.Verify()
		ok := err == nil
		value.PinMatches = &ok
		if err != nil {
			value.PinError = err.Error()
		}
	}
	return value
}
