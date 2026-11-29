package bus

import (
	"slices"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestBusyStaleForNeedsABusySessionAndALimit(t *testing.T) {
	now := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	limits := SessionLimits{BusyStaleAfter: 30 * time.Minute}
	for _, test := range []struct {
		name   string
		limits SessionLimits
		state  model.SessionState
		when   string
		stale  bool
		age    time.Duration
	}{
		{"just under", limits, model.StateBusy, at(30*time.Minute - time.Second), false, 0},
		{"at the limit", limits, model.StateBusy, at(30 * time.Minute), true, 30 * time.Minute},
		{"hours", limits, model.StateBusy, at(5 * time.Hour), true, 5 * time.Hour},
		{"limit off", SessionLimits{}, model.StateBusy, at(5 * time.Hour), false, 0},
		{"ready", limits, model.StateReady, at(5 * time.Hour), false, 0},
		{"approval", limits, model.StateApproval, at(5 * time.Hour), false, 0},
		{"unreadable time", limits, model.StateBusy, "yesterday", false, 0},
		{"no time", limits, model.StateBusy, "", false, 0},
	} {
		age, stale := test.limits.BusyStaleFor(test.state, test.when, now)
		if stale != test.stale || age != test.age {
			t.Errorf("%s: got %v, %v; want %v, %v", test.name, age, stale, test.age, test.stale)
		}
	}
}

func TestAgeWords(t *testing.T) {
	for age, want := range map[time.Duration]string{
		0: "0 min", 59*time.Minute + 59*time.Second: "59 min", time.Hour: "1 h", 5*time.Hour + 3*time.Minute: "5 h 3 min", 40 * time.Hour: "40 h",
		48 * time.Hour: "2 days", 71*time.Hour + 59*time.Minute: "2 days", 75 * time.Hour: "3 days",
	} {
		if got := AgeWords(age); got != want {
			t.Errorf("AgeWords(%v) = %q, want %q", age, got, want)
		}
	}
}

func TestAStoreStartsWithTheDefaultSessionLimits(t *testing.T) {
	want := SessionLimits{BusyStaleAfter: 30 * time.Minute, InactiveWarningAfter: 4 * time.Hour, HideIdleAfter: 72 * time.Hour}
	if got := StoreAt(t.TempDir()).SessionLimits(); got != want {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
	custom := SessionLimits{BusyStaleAfter: time.Minute}
	if got := StoreAt(t.TempDir(), WithSessionLimits(custom)).SessionLimits(); got != custom {
		t.Fatalf("limits = %+v, want %+v", got, custom)
	}
	service := &Service{Store: StoreAt(t.TempDir(), WithSessionLimits(custom))}
	if got := service.SessionLimits(); got != custom {
		t.Fatalf("service limits = %+v, want %+v", got, custom)
	}
}

func TestHideIdleRowsLeavesOutOnlyOldSessionsOfUnknownLiveness(t *testing.T) {
	now := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	limits := SessionLimits{HideIdleAfter: 72 * time.Hour}
	rows := []AgentInfo{
		{ID: "a", UpdatedAt: at(100 * time.Hour)},                                 // idle, unknown: hidden
		{ID: "b", UpdatedAt: at(100 * time.Hour), State: model.StateBusy},         // busy but old: hidden
		{ID: "c", UpdatedAt: at(72 * time.Hour)},                                  // exactly at the limit: shown
		{ID: "d", UpdatedAt: at(10 * time.Hour)},                                  // recent
		{ID: "e", UpdatedAt: at(100 * time.Hour), Liveness: model.LivenessAlive},  // owner alive
		{ID: "f", UpdatedAt: at(100 * time.Hour), State: model.StateApproval},     // waits for its owner
		{ID: "g", UpdatedAt: at(100 * time.Hour), Self: true},                     // the caller
		{ID: "h", UpdatedAt: "not a time"},                                        // unreadable
		{ID: "i", UpdatedAt: at(100 * time.Hour), Liveness: model.LivenessExited}, // exited
		{ID: "j", UpdatedAt: at(100 * time.Hour), State: model.StateRetired},      // retired
	}
	shown, hidden := limits.HideIdleRows(rows, now)
	ids := make([]string, 0, len(shown))
	for _, row := range shown {
		ids = append(ids, row.ID)
	}
	if hidden != 2 || !slices.Equal(ids, []string{"c", "d", "e", "f", "g", "h", "i", "j"}) {
		t.Fatalf("shown %v, hidden %d", ids, hidden)
	}
	if shown, hidden := (SessionLimits{}).HideIdleRows(rows, now); hidden != 0 || len(shown) != len(rows) {
		t.Fatalf("with the limit off: shown %d, hidden %d", len(shown), hidden)
	}
}

func TestHideIdleSessionsLeavesOutOnlyOldSessionsOfUnknownLiveness(t *testing.T) {
	now := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	limits := SessionLimits{HideIdleAfter: 72 * time.Hour}
	sessions := []model.Session{
		{ID: "a", UpdatedAt: at(100 * time.Hour), Liveness: model.LivenessUnknown},
		{ID: "b", UpdatedAt: at(100 * time.Hour), Liveness: model.LivenessAlive},
		{ID: "c", UpdatedAt: at(100 * time.Hour), State: model.StateApproval},
		{ID: "d", UpdatedAt: at(100 * time.Hour), Retired: true},
		{ID: "e", UpdatedAt: at(1 * time.Hour)},
	}
	shown, hidden := limits.HideIdleSessions(sessions, now)
	if hidden != 1 || len(shown) != 4 || shown[0].ID != "b" {
		t.Fatalf("shown %v, hidden %d", shown, hidden)
	}
}
