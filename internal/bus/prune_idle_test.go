package bus

import (
	"maps"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// aged saves a session as it was last active ago.
func aged(t *testing.T, store Store, v model.Session, ago time.Duration, change func(*model.Session)) model.Session {
	t.Helper()
	v.UpdatedAt = time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)
	if change != nil {
		change(&v)
	}
	if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPruneIdleRetiresOnlyOldSessionsOfUnknownLiveness(t *testing.T) {
	store := fixtureStore(t)
	day := 24 * time.Hour
	idle, _ := register(t, store, "codex")
	idle = aged(t, store, idle, 20*day, nil)
	recent, _ := register(t, store, "codex")
	recent = aged(t, store, recent, 2*day, nil)
	prompt, _ := register(t, store, "codex")
	prompt = aged(t, store, prompt, 20*day, func(v *model.Session) { v.State = model.StateApproval })
	held, _ := register(t, store, "codex")
	queuedFor(t, store, recent, held.ID)
	held = aged(t, store, held, 20*day, func(v *model.Session) { v.ApprovalHeld = 1 })
	chosen, _ := register(t, store, "codex")
	chosen = aged(t, store, chosen, 20*day, nil)

	if report, err := store.PruneIdle(false, nil, DefaultRetiredRetention, 0); err != nil || len(idleRetired(report)) != 0 {
		t.Fatalf("with the idle window off prune retired %+v, %v", report.Sessions, err)
	}
	preview, err := store.PruneIdle(true, []string{chosen.ID}, DefaultRetiredRetention, 10*day)
	if err != nil {
		t.Fatal(err)
	}
	checkReasons(t, preview, map[string]string{idle.ID: model.IdleRetirementReason, chosen.ID: "explicit_cleanup"})
	checkRetired(t, store, map[string]bool{idle.ID: false, chosen.ID: false})
	report, err := store.PruneIdle(false, nil, DefaultRetiredRetention, 10*day)
	if err != nil {
		t.Fatal(err)
	}
	checkReasons(t, report, map[string]string{idle.ID: model.IdleRetirementReason, chosen.ID: model.IdleRetirementReason})
	checkRetired(t, store, map[string]bool{idle.ID: true, chosen.ID: true, recent.ID: false, prompt.ID: false, held.ID: false})
	if current, _ := store.session(idle.ID); current.RetiredReason != model.IdleRetirementReason || current.State != model.StateRetired {
		t.Fatalf("the idle session was saved as %q / %q", current.State, current.RetiredReason)
	}
	again, err := store.PruneIdle(false, nil, DefaultRetiredRetention, 10*day)
	if err != nil || len(idleRetired(again)) != 0 {
		t.Fatalf("a second run retired more: %+v %v", again.Sessions, err)
	}
	if _, err := store.PruneIdle(false, nil, DefaultRetiredRetention, -time.Hour); err == nil {
		t.Fatal("a negative idle window was accepted")
	}
}

// checkReasons compares the idle and explicit retirements of a report with what is wanted.
func checkReasons(t *testing.T, report PruneReport, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, item := range report.Sessions {
		if item.Reason == model.IdleRetirementReason || item.Reason == "explicit_cleanup" {
			got[item.ID] = item.Reason
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("retired %v, want %v", got, want)
	}
}

// checkRetired compares the retired flag of each session with what is wanted.
func checkRetired(t *testing.T, store Store, want map[string]bool) {
	t.Helper()
	for id, retired := range want {
		current, err := store.session(id)
		if err != nil || current.Retired != retired {
			t.Fatalf("%s: retired = %v, want %v (%v)", id, current.Retired, retired, err)
		}
	}
}

// A session whose owner is alive is never retired for being idle, however old.
func TestPruneIdleNeverRetiresASessionWithALiveOwner(t *testing.T) {
	registry, err := agent.NewRegistry(livenessStub{result: model.LivenessAlive})
	if err != nil {
		t.Fatal(err)
	}
	store := fixtureStore(t)
	store.registry = registry
	live, _ := register(t, store, "fixture")
	aged(t, store, live, 30*24*time.Hour, nil)
	report, err := store.PruneIdle(false, nil, DefaultRetiredRetention, time.Hour)
	if err != nil || len(idleRetired(report)) != 0 {
		t.Fatalf("a live session was retired: %+v %v", report.Sessions, err)
	}
	checkRetired(t, store, map[string]bool{live.ID: false})
}

// PruneRetired, which the old callers use, never retires for idleness.
func TestPruneRetiredDoesNotRetireIdleSessions(t *testing.T) {
	store := fixtureStore(t)
	idle, _ := register(t, store, "codex")
	aged(t, store, idle, 30*24*time.Hour, nil)
	report, err := store.PruneRetired(false, nil, DefaultRetiredRetention)
	if err != nil || len(idleRetired(report)) != 0 {
		t.Fatalf("prune retired an idle session: %+v %v", report.Sessions, err)
	}
	checkRetired(t, store, map[string]bool{idle.ID: false})
}

func TestPruneIdleKeepsMessageHistory(t *testing.T) {
	store := fixtureStore(t)
	from, key := register(t, store, "codex")
	to, _ := register(t, store, "codex")
	msg, _, _, err := store.ReserveMessage(SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: newID(), Body: "history"})
	if err != nil {
		t.Fatal(err)
	}
	aged(t, store, to, 30*24*time.Hour, nil)
	if report, err := store.PruneIdle(false, nil, DefaultRetiredRetention, time.Hour); err != nil || len(idleRetired(report)) == 0 {
		t.Fatalf("nothing retired: %+v %v", report, err)
	}
	if _, err := store.message(msg.ID); err != nil {
		t.Fatalf("prune lost the message: %v", err)
	}
}

// idleRetired lists the sessions a prune report says it retired for being idle.
func idleRetired(report PruneReport) []string {
	var ids []string
	for _, item := range report.Sessions {
		if item.Reason == model.IdleRetirementReason {
			ids = append(ids, item.ID)
		}
	}
	return ids
}
