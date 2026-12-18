package mcpserver

import (
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestIdleForTextSaysHowLongAgoOnlyWhenItMatters(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	for _, test := range []struct {
		name string
		row  bus.AgentInfo
		want string
	}{
		{"just now", bus.AgentInfo{UpdatedAt: at(time.Minute)}, ""},
		{"one second under the limit", bus.AgentInfo{UpdatedAt: at(idleForAfter - time.Second)}, ""},
		{"at the limit", bus.AgentInfo{UpdatedAt: at(idleForAfter)}, "10 min"},
		{"hours", bus.AgentInfo{UpdatedAt: at(5*time.Hour + 3*time.Minute)}, "5 h 3 min"},
		{"days", bus.AgentInfo{UpdatedAt: at(72 * time.Hour)}, "3 days"},
		{"own row", bus.AgentInfo{UpdatedAt: at(72 * time.Hour), Self: true}, ""},
		{"no time", bus.AgentInfo{}, ""},
		{"unreadable time", bus.AgentInfo{UpdatedAt: "yesterday"}, ""},
		{"time in the future", bus.AgentInfo{UpdatedAt: now.Add(time.Hour).Format(time.RFC3339)}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := idleForText(test.row, now); got != test.want {
				t.Fatalf("idleForText = %q, want %q", got, test.want)
			}
		})
	}
}

// The time since the last activity is shown next to a name and changes nothing
// else: the same rows, in the same order, with the same state and liveness. A
// long-idle session is not marked dead, left out or replaced by another.
func TestIdleForOnlyAddsTheTimeToTheRows(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	restore := clock
	clock = func() time.Time { return now }
	t.Cleanup(func() { clock = restore })
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	rows := []bus.AgentInfo{
		{ID: "claude:old", Name: "lead", UpdatedAt: at(42 * time.Hour), Liveness: model.LivenessAlive},
		{ID: "claude:new", Name: "lead (3)", UpdatedAt: at(2 * time.Minute), Liveness: model.LivenessAlive},
		{ID: "codex:old", Name: "RMT", UpdatedAt: at(100 * time.Hour), State: model.StateBusy},
		{ID: "codex:self", Name: "me", UpdatedAt: at(100 * time.Hour), Self: true},
	}
	shown := localAgents(rows)
	if len(shown) != len(rows) {
		t.Fatalf("rows = %d, want %d", len(shown), len(rows))
	}
	for i, row := range shown {
		want := rows[i]
		if row.ID != want.ID || row.Name != want.Name || row.State != want.State || row.Liveness != want.Liveness || row.Self != want.Self {
			t.Fatalf("row %d changed: %+v, was %+v", i, row, want)
		}
	}
	if got := []string{shown[0].IdleFor, shown[1].IdleFor, shown[2].IdleFor, shown[3].IdleFor}; got[0] != "42 h" || got[1] != "" || got[2] != "4 days" || got[3] != "" {
		t.Fatalf("idle_for = %q", got)
	}
}
