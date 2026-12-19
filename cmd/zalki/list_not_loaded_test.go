package main

import (
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// A ready or busy chat that its client says is not loaded shows "not loaded"; a
// chat that waits for approval, or that the client does not mention, keeps its state.
func TestListShowsAChatThatIsNotLoaded(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	fake := &fakeDiagnostics{
		sessions: []model.Session{
			{ID: "codex:aaaa", State: model.StateReady, UpdatedAt: now},
			{ID: "codex:bbbb", State: model.StateBusy, UpdatedAt: now},
			{ID: "codex:cccc", State: model.StateApproval, UpdatedAt: now},
			{ID: "codex:dddd", State: model.StateReady, UpdatedAt: now},
		},
		notLoaded: map[string]bool{"codex:aaaa": true, "codex:bbbb": true, "codex:cccc": true},
	}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("list = %q", lines)
	}
	for i, want := range []string{"not loaded", "not loaded", "needs approval", "ready"} {
		if !strings.Contains(lines[i+1], want) {
			t.Fatalf("line %d = %q, want %q", i+1, lines[i+1], want)
		}
	}
}

// A ready or busy chat that its client proves was archived shows "archived",
// also when the client says it is not loaded (an archived chat is not loaded). A
// chat that waits for approval keeps its state; one without a fact keeps its own.
func TestListShowsAChatThatWasArchived(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	fake := &fakeDiagnostics{
		sessions: []model.Session{
			{ID: "codex:aaaa", State: model.StateReady, UpdatedAt: now},
			{ID: "codex:bbbb", State: model.StateBusy, UpdatedAt: now},
			{ID: "codex:cccc", State: model.StateApproval, UpdatedAt: now},
			{ID: "codex:dddd", State: model.StateReady, UpdatedAt: now},
		},
		notLoaded: map[string]bool{"codex:aaaa": true, "codex:bbbb": true},
		archived:  map[string]bool{"codex:aaaa": true, "codex:bbbb": true, "codex:cccc": true},
	}
	cmd, out, _ := portCommand()
	if err := runList(cmd, fake, false, false); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("list = %q", lines)
	}
	for i, want := range []string{"archived", "archived", "needs approval", "ready"} {
		if !strings.Contains(lines[i+1], want) {
			t.Fatalf("line %d = %q, want %q", i+1, lines[i+1], want)
		}
	}
}
