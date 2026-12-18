package main

import (
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestLastActiveWordSaysHowLongAgo(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	for _, test := range []struct{ name, stored, want string }{
		{"seconds", at(20 * time.Second), "now"},
		{"future", at(-time.Hour), "now"},
		{"minutes", at(12 * time.Minute), "12 min ago"},
		{"hours", at(42 * time.Hour), "42 h ago"},
		{"days", at(100 * time.Hour), "4 days ago"},
		{"no time", "", "-"},
		{"unreadable", "yesterday", "-"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := lastActiveWord(test.stored, now); got != test.want {
				t.Fatalf("lastActiveWord = %q, want %q", got, test.want)
			}
		})
	}
}

// The list shows when each session was last active, next to its state, and
// still lists a session that has been quiet for days.
func TestListShowsLastActivityInItsOwnColumn(t *testing.T) {
	now := time.Now()
	fake := &fakeDiagnostics{sessions: []model.Session{
		{ID: "claude:aaaa", State: model.StateReady, Liveness: model.LivenessAlive, UpdatedAt: now.Add(-42 * time.Hour).UTC().Format(time.RFC3339Nano)},
		{ID: "claude:bbbb", State: model.StateReady, Liveness: model.LivenessAlive, UpdatedAt: now.UTC().Format(time.RFC3339Nano)},
	}}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "LAST ACTIVE") {
		t.Fatalf("list = %q", lines)
	}
	if !strings.Contains(lines[1], "claude:aaaa") || !strings.Contains(lines[1], "ready  42 h ago") || !strings.Contains(lines[2], "ready  now") {
		t.Fatalf("rows = %q", lines[1:])
	}
}
