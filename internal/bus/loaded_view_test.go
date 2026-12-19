package bus

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// loadedCodexAdapter is the stub Codex adapter that can also say which chats are loaded.
type loadedCodexAdapter struct {
	stubCodexAdapter
	ask func(context.Context, []model.Session) map[string]bool
}

func (a loadedCodexAdapter) LoadedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	return a.ask(ctx, sessions)
}

func loadedService(t *testing.T, ask func(context.Context, []model.Session) map[string]bool) Service {
	t.Helper()
	registry, err := agent.NewRegistry(loadedCodexAdapter{ask: ask}, stubClaudeAdapter{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	return Service{Store: Store{dir: t.TempDir() + "/state", registry: registry}}
}

// sameRows checks that shown has the rows of given, in the same order.
func sameRows(t *testing.T, given, shown []AgentInfo) {
	t.Helper()
	if len(shown) != len(given) {
		t.Fatalf("rows = %d, want %d", len(shown), len(given))
	}
	for i, row := range shown {
		if row.ID != given[i].ID {
			t.Fatalf("row %d is %s, want %s", i, row.ID, given[i].ID)
		}
	}
}

// sameStoredSession checks that the stored session of before was not changed.
func sameStoredSession(t *testing.T, store Store, before model.Session) {
	t.Helper()
	after, err := store.session(before.ID)
	if err != nil || after.State != before.State || after.UpdatedAt != before.UpdatedAt || after.Generation != before.Generation {
		t.Fatalf("the stored session was changed: %+v %v", after, err)
	}
}

// A chat that its client says is not loaded shows idle_wake false. A chat that is
// loaded, one the client says nothing about, and a chat of a client that cannot
// say stay as they are. Nothing is stored, and no row is added, left out or moved.
func TestAChatThatIsNotLoadedShowsItCannotWakeAndNothingElseChanges(t *testing.T) {
	var notLoaded, loaded model.Session
	service := loadedService(t, func(_ context.Context, sessions []model.Session) map[string]bool {
		answers := map[string]bool{}
		for _, v := range sessions {
			switch v.ID {
			case notLoaded.ID:
				answers[v.ID] = false
			case loaded.ID:
				answers[v.ID] = true
			}
		}
		return answers
	})
	notLoaded, _ = register(t, service.Store, "codex")
	loaded, _ = register(t, service.Store, "codex")
	silent, _ := register(t, service.Store, "codex")
	other, _ := register(t, service.Store, "claude")
	rows := listed(t, service)
	before, err := service.Store.session(notLoaded.ID)
	if err != nil {
		t.Fatal(err)
	}
	shown := service.ShowLoadedChats(t.Context(), rows)
	sameRows(t, rows, shown)
	if got := rowOf(t, shown, notLoaded.ID); got.IdleWake == nil || *got.IdleWake {
		t.Fatalf("a chat that is not loaded must show idle_wake false: %+v", got)
	}
	for _, id := range []string{loaded.ID, silent.ID, other.ID} {
		if got := rowOf(t, shown, id); got.IdleWake != nil {
			t.Fatalf("%s must keep its row: %+v", id, got)
		}
	}
	if rowOf(t, rows, notLoaded.ID).IdleWake != nil {
		t.Fatal("the rows that were given were changed")
	}
	sameStoredSession(t, service.Store, before)
}

// Only chats that can be asked are asked: not the caller's own, not one that
// already cannot wake, and not one of a client that cannot say.
func TestOnlyChatsThatCanBeAskedAreAsked(t *testing.T) {
	var asked atomic.Int32
	service := loadedService(t, func(_ context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		return map[string]bool{}
	})
	mine, _ := register(t, service.Store, "codex")
	cannot, _ := register(t, service.Store, "codex")
	asking, _ := register(t, service.Store, "codex")
	register(t, service.Store, "claude")
	rows := listed(t, service)
	for i := range rows {
		switch rows[i].ID {
		case mine.ID:
			rows[i].Self = true
		case cannot.ID:
			no := false
			rows[i].IdleWake = &no
		}
	}
	service.ShowLoadedChats(t.Context(), rows)
	if asked.Load() != 1 {
		t.Fatalf("%d chats were asked, want only %s", asked.Load(), asking.ID)
	}
}

// A client that answers after the caller is done, or that panics, changes nothing.
func TestALateOrBrokenAnswerChangesNothing(t *testing.T) {
	var target model.Session
	said := func(_ context.Context, sessions []model.Session) map[string]bool {
		return map[string]bool{sessions[0].ID: false}
	}
	service := loadedService(t, said)
	target, _ = register(t, service.Store, "codex")
	rows := listed(t, service)
	done, cancel := context.WithCancel(t.Context())
	cancel()
	if got := service.ShowLoadedChats(done, rows); rowOf(t, got, target.ID).IdleWake != nil {
		t.Fatal("an answer after the time of the caller ended was used")
	}
	service = loadedService(t, func(context.Context, []model.Session) map[string]bool { panic("broken client") })
	target, _ = register(t, service.Store, "codex")
	if got := service.ShowLoadedChats(t.Context(), listed(t, service)); rowOf(t, got, target.ID).IdleWake != nil {
		t.Fatal("a client that panicked changed a row")
	}
}

// loadedAsks counts the chats that the client was asked about.
func loadedAsks(asked *atomic.Int32) func(context.Context, []model.Session) map[string]bool {
	return func(_ context.Context, sessions []model.Session) map[string]bool {
		asked.Add(int32(len(sessions)))
		answers := map[string]bool{}
		for _, v := range sessions {
			answers[v.ID] = false
		}
		return answers
	}
}

// A chat that registered again under the same ID gets another generation and is
// not asked about: the row was built from the old registration. An unchanged chat
// is asked.
func TestAChatThatRegisteredAgainIsNotAskedAboutItsOldRow(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*model.Session)
		asked  int32
	}{
		{"nothing changed", func(*model.Session) {}, 1},
		{"another generation", func(v *model.Session) { v.Generation = model.NewUUID() }, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var asked atomic.Int32
			service := loadedService(t, loadedAsks(&asked))
			target, _ := register(t, service.Store, "codex")
			rows := listed(t, service)
			stored, err := service.Store.session(target.ID)
			if err != nil {
				t.Fatal(err)
			}
			test.change(&stored)
			if err := service.Store.saveSession(stored); err != nil {
				t.Fatal(err)
			}
			shown := service.ShowLoadedChats(t.Context(), rows)
			if asked.Load() != test.asked {
				t.Fatalf("%d chats were asked, want %d", asked.Load(), test.asked)
			}
			if got := rowOf(t, shown, target.ID); (got.IdleWake != nil) != (test.asked == 1) {
				t.Fatalf("row = %+v", got)
			}
		})
	}
}

// No question for nobody, and none after the caller is gone: the journal is not
// opened at all, so its lock is not waited for outside the time limit.
func TestNoQuestionOpensTheJournalWhenThereIsNothingToAsk(t *testing.T) {
	var asked atomic.Int32
	service := loadedService(t, loadedAsks(&asked))
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	rows := []AgentInfo{{ID: "codex:" + model.NewUUID()}}
	service.ShowLoadedChats(t.Context(), nil)
	service.ShowLoadedChats(t.Context(), []AgentInfo{{ID: rows[0].ID, Self: true}})
	service.ShowLoadedChats(gone, rows)
	service.NotLoadedChats(gone, []model.Session{{ID: rows[0].ID, Kind: "codex"}})
	service.NotLoadedChats(t.Context(), nil)
	if _, err := os.Stat(service.Store.dir); !os.IsNotExist(err) {
		t.Fatalf("the state folder was opened: %v", err)
	}
	if asked.Load() != 0 {
		t.Fatalf("%d chats were asked", asked.Load())
	}
}

// When the time limit ends, the answers that came in time stay: a profile that
// did not answer gives none, and does not take the answers of the others.
func TestTheTimeLimitKeepsTheAnswersThatCameInTime(t *testing.T) {
	var fast model.Session
	service := loadedService(t, func(ctx context.Context, _ []model.Session) map[string]bool {
		<-ctx.Done() // the slow profile uses the whole time
		return map[string]bool{fast.ID: false}
	})
	fast, _ = register(t, service.Store, "codex")
	started := time.Now()
	shown := service.ShowLoadedChats(t.Context(), listed(t, service))
	if got := rowOf(t, shown, fast.ID); got.IdleWake == nil || *got.IdleWake {
		t.Fatalf("the answer that came in time was dropped: %+v", got)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("the question took %v", took)
	}
}

// A caller that leaves while the question is open gets no answer from it: the
// answer of the client is dropped, not shown.
func TestAnAnswerIsDroppedWhenTheCallerLeavesDuringTheQuestion(t *testing.T) {
	var target model.Session
	caller, leave := context.WithCancel(t.Context())
	service := loadedService(t, func(context.Context, []model.Session) map[string]bool {
		leave()
		return map[string]bool{target.ID: false}
	})
	target, _ = register(t, service.Store, "codex")
	shown := service.ShowLoadedChats(caller, listed(t, service))
	if got := rowOf(t, shown, target.ID); got.IdleWake != nil {
		t.Fatalf("an answer that came after the caller left was shown: %+v", got)
	}
}
