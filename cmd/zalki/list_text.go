package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

const (
	listTaskWidth   = 60
	listFolderWidth = 40
	noSessionsMsg   = "No sessions are registered."
	noSessionsFix   = "start a client with Zalki set up, then run zalki list again; zalki doctor checks the setup."
)

// printSessions is the words form of zalki list: one line per session with the
// address to send to, its name, its folder, what it is doing now and its own
// task claim.
func printSessions(cmd *cobra.Command, sessions []model.Session, facts chatFacts, limits bus.SessionLimits, now time.Time) error {
	out := cmd.OutOrStdout()
	if len(sessions) == 0 {
		_, err := fmt.Fprintf(out, "%s\nNext: %s\n", noSessionsMsg, noSessionsFix)
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "SESSION\tNAME\tFOLDER\tSTATE\tLAST ACTIVE\tTASK")
	home, _ := os.UserHomeDir()
	for _, s := range sessions {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", plainText(s.ID), orDash(plainText(s.Name)), orDash(shortenLeft(plainText(bus.ShortFolder(s.CWD, home)), listFolderWidth)), listStateWord(s, facts, limits, now), lastActiveWord(s.UpdatedAt, now), orDash(shorten(plainText(s.Task), listTaskWidth)))
	}
	return table.Flush()
}

// listContext is the context of the command, or a plain one when it has none.
func listContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

// chatFacts is what the clients say about the chats of one listing, for sure. A
// chat that is in none of them has no fact.
type chatFacts struct {
	notLoaded map[string]bool // the chat is not loaded in its client's background service: it takes no direct message
	archived  map[string]bool // the chat was archived in its client
}

// listedChatFacts asks the clients about the listed sessions within one time
// limit: the loaded chats first, then the archived ones.
func listedChatFacts(cmd *cobra.Command, port diagnosticsPort, sessions []model.Session) chatFacts {
	ctx := bus.WithQuestionBudget(listContext(cmd))
	return chatFacts{notLoaded: port.NotLoadedChats(ctx, sessions), archived: port.ArchivedChats(ctx, sessions)}
}

// listStateWord is the state of a session as the list shows it. A ready or busy
// chat that its client proves was archived shows "archived"; one that its client
// says is not loaded right now shows "no direct send": a closed chat and a chat
// that runs outside the background service both look like this, and neither takes
// a direct message. A chat in an approval state keeps its word.
func listStateWord(s model.Session, facts chatFacts, limits bus.SessionLimits, now time.Time) string {
	word := sessionStateWord(s, limits, now)
	if word == "ready" || word == "busy" || strings.HasPrefix(word, "busy (") {
		switch {
		case facts.archived[s.ID]:
			return "archived"
		case facts.notLoaded[s.ID]:
			return "no direct send"
		}
	}
	return word
}

// sessionStateWord is one plain word for what a session is doing now. A busy
// session with no hook for longer than the limit says so: it may be idle.
func sessionStateWord(s model.Session, limits bus.SessionLimits, now time.Time) string {
	switch {
	case s.Retired || s.State == model.StateRetired:
		return "retired"
	case s.Liveness == model.LivenessExited:
		return "exited"
	case s.State == model.StateApproval:
		return "needs approval"
	case s.State == model.StateBusy:
		if age, stale := limits.BusyStaleFor(s.State, s.UpdatedAt, now); stale {
			return "busy (no activity for " + bus.AgeWords(age) + ")"
		}
		return "busy"
	}
	return "ready"
}

// lastActiveWord is how long ago a session was last active, or "-" when its
// time cannot be read. It only describes the row; no session is hidden or
// chosen by it.
func lastActiveWord(updatedAt string, now time.Time) string {
	updated, err := time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return "-"
	}
	if age := now.Sub(updated); age >= time.Minute {
		return bus.AgeWords(age) + " ago"
	}
	return "now"
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// shorten cuts s to at most n characters and marks the cut with "...".
func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n-3]) + "..."
}

// shortenLeft cuts s to at most n characters from the left and marks the cut
// with "…", so the end of a path stays visible.
func shortenLeft(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return "…" + string(runes[len(runes)-(n-1):])
}
