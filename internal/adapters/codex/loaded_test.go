package codex

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// askLoaded runs LoadedChats for the sessions against a fake control socket. The
// fake has loaded exactly spec.Thread, unless its mode says otherwise.
func askLoaded(t *testing.T, spec fakeCodex, others int) (map[string]bool, string, observedCodex) {
	t.Helper()
	root, listener := listenCodexControl(t)
	defer listener.Close()
	spec.Home, spec.Thread = root, model.NewUUID()
	calls := serveFakeCodex(t, listener, spec)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sessions := make([]model.Session, 1, 1+others)
	sessions[0] = model.Session{ID: "codex:" + spec.Thread, Kind: "codex", NativeID: spec.Thread, NativeConfigDir: root}
	for range others {
		other := model.NewUUID()
		sessions = append(sessions, model.Session{ID: "codex:" + other, Kind: "codex", NativeID: other, NativeConfigDir: root})
	}
	answers := New(false, "fixture.json").LoadedChats(ctx, sessions)
	var seen observedCodex
	select {
	case seen = <-calls:
	case <-time.After(3 * time.Second):
	}
	return answers, sessions[0].ID, seen
}

func TestALoadedThreadIsSaidToBeLoadedAndOthersNot(t *testing.T) {
	answers, id, seen := askLoaded(t, fakeCodex{}, 1)
	if len(answers) != 2 || !answers[id] {
		t.Fatalf("answers = %v, want the loaded thread true", answers)
	}
	falses := 0
	for other, loaded := range answers {
		if other != id && !loaded {
			falses++
		}
	}
	if falses != 1 {
		t.Fatalf("a thread that is not in the list must be said not to be loaded: %v", answers)
	}
	// One connection serves all sessions of the profile, and nothing is written.
	if got := strings.Join(seen.methods, ","); got != "initialize,initialized,thread/loaded/list" || len(seen.forbidden) != 0 {
		t.Fatalf("methods = %q, forbidden = %v", got, seen.forbidden)
	}
}

func TestAnAnswerNeedsOneCompleteListOfUUIDsFromTheSameProfileAndAKnownVersion(t *testing.T) {
	for _, test := range []struct {
		name    string
		spec    fakeCodex
		want    map[bool]bool
		methods string
	}{
		{"no thread is loaded", fakeCodex{Mode: "not-loaded"}, map[bool]bool{false: true}, "initialize,initialized,thread/loaded/list"},
		{"the ID is in upper case", fakeCodex{Mode: "upper-case-id"}, map[bool]bool{true: true}, "initialize,initialized,thread/loaded/list"},
		{"another profile answers", fakeCodex{Mode: "home"}, nil, "initialize"},
		{"a server older than the checked version", fakeCodex{Mode: "old"}, nil, "initialize,initialized"},
		{"an answer without a list", fakeCodex{Mode: "missing-page-data"}, nil, "initialize,initialized,thread/loaded/list"},
		{"an answer that points to a next page", fakeCodex{Mode: "paged"}, nil, "initialize,initialized,thread/loaded/list"},
		{"a next page that points to itself", fakeCodex{Mode: "repeated-cursor"}, nil, "initialize,initialized,thread/loaded/list"},
		{"an empty next-page cursor", fakeCodex{Mode: "empty-cursor"}, nil, "initialize,initialized,thread/loaded/list"},
		{"one ID that is not a UUID", fakeCodex{Mode: "bad-id"}, nil, "initialize,initialized,thread/loaded/list"},
		{"an empty ID", fakeCodex{Mode: "empty-id"}, nil, "initialize,initialized,thread/loaded/list"},
	} {
		t.Run(test.name, func(t *testing.T) {
			answers, id, seen := askLoaded(t, test.spec, 0)
			if test.want == nil {
				if len(answers) != 0 {
					t.Fatalf("answers = %v, want none", answers)
				}
			} else if got, ok := answers[id]; !ok || !test.want[got] {
				t.Fatalf("answers = %v, want %v", answers, test.want)
			}
			if strings.Join(seen.methods, ",") != test.methods {
				t.Fatalf("methods = %v, want %s", seen.methods, test.methods)
			}
			if len(seen.forbidden) != 0 {
				t.Fatalf("a method that changes a chat was called: %v", seen.forbidden)
			}
		})
	}
}

func TestNoControlSocketGivesNoAnswer(t *testing.T) {
	root, listener := listenCodexControl(t)
	listener.Close()
	thread := model.NewUUID()
	v := model.Session{ID: "codex:" + thread, Kind: "codex", NativeID: thread, NativeConfigDir: root}
	if got := New(false, "fixture.json").LoadedChats(t.Context(), []model.Session{v}); len(got) != 0 {
		t.Fatalf("answers = %v, want none", got)
	}
	blank := model.Session{ID: "codex:x", Kind: "codex", NativeID: "not a thread", NativeConfigDir: root}
	if got := New(false, "fixture.json").LoadedChats(t.Context(), []model.Session{blank}); len(got) != 0 {
		t.Fatalf("a session without a thread ID got an answer: %v", got)
	}
}

// profile starts a fake control socket with its own profile folder and returns a
// session of a thread in it.
func profile(t *testing.T, spec fakeCodex) model.Session {
	t.Helper()
	root, listener := listenCodexControl(t)
	t.Cleanup(func() { listener.Close() })
	spec.Home, spec.Thread = root, model.NewUUID()
	serveFakeCodex(t, listener, spec)
	return model.Session{ID: "codex:" + spec.Thread, Kind: "codex", NativeID: spec.Thread, NativeConfigDir: root}
}

// Several profiles are asked at the same time, but never more than four.
func TestProfilesAreAskedTogetherButNotMoreThanFour(t *testing.T) {
	var inFlight, most atomic.Int32
	slow := func(method string) {
		if method != "thread/loaded/list" {
			return
		}
		now := inFlight.Add(1)
		defer inFlight.Add(-1)
		for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
		}
		time.Sleep(200 * time.Millisecond)
	}
	sessions := make([]model.Session, 8)
	for i := range sessions {
		sessions[i] = profile(t, fakeCodex{BeforeResponse: slow})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	answers := New(false, "fixture.json").LoadedChats(ctx, sessions)
	if len(answers) != 8 {
		t.Fatalf("answers = %d, want 8", len(answers))
	}
	if got := most.Load(); got < 2 || got > 4 {
		t.Fatalf("%d profiles were asked at the same time, want 2 to 4", got)
	}
}

// One slow profile does not use the time of the others: a profile that answers in
// time keeps its answer, and the slow one gives none.
func TestASlowProfileDoesNotHideTheAnswerOfAFastOne(t *testing.T) {
	for range 4 {
		sleepy := func(method string) {
			if method == "thread/loaded/list" {
				time.Sleep(3 * time.Second)
			}
		}
		slowChat := profile(t, fakeCodex{BeforeResponse: sleepy})
		fast := make([]model.Session, 3)
		for i := range fast {
			fast[i] = profile(t, fakeCodex{})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
		started := time.Now()
		answers := New(false, "fixture.json").LoadedChats(ctx, append([]model.Session{slowChat}, fast...))
		cancel()
		if _, said := answers[slowChat.ID]; said {
			t.Fatal("the slow profile gave an answer")
		}
		for _, v := range fast {
			if loaded, said := answers[v.ID]; !said || !loaded {
				t.Fatalf("fast profile %s: loaded %v, said %v, want both true", v.ID, loaded, said)
			}
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Fatalf("the question took %v", took)
		}
	}
}

// takeSlot gives up at once when the time is over, even with a free place, and
// stops waiting for a place when the time ends.
func TestTakeSlotStopsWhenTheTimeEnds(t *testing.T) {
	slots := make(chan struct{}, 1)
	if !takeSlot(t.Context(), slots) {
		t.Fatal("a free place was not taken")
	}
	waiting, end := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer end()
	started := time.Now()
	if takeSlot(waiting, slots) || time.Since(started) > 2*time.Second {
		t.Fatalf("a full list of places made the caller wait past its time (%v)", time.Since(started))
	}
	<-slots
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for range 20 {
		if takeSlot(gone, slots) {
			t.Fatal("a place was taken after the time was over")
		}
	}
}

// No profile answers once the time is over.
func TestNoProfileAnswersAfterTheTimeIsOver(t *testing.T) {
	sessions := make([]model.Session, 6)
	for i := range sessions {
		sessions[i] = profile(t, fakeCodex{})
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if answers := New(false, "fixture.json").LoadedChats(gone, sessions); len(answers) != 0 {
		t.Fatalf("answers = %v, want none", answers)
	}
}

// With the queue fallback on, the adapter says nothing and does not connect.
func TestWithTheQueueFallbackOnTheAdapterSaysNothing(t *testing.T) {
	var asked atomic.Int32
	session := profile(t, fakeCodex{BeforeResponse: func(string) { asked.Add(1) }})
	if answers := New(true, "fixture.json").LoadedChats(t.Context(), []model.Session{session}); len(answers) != 0 {
		t.Fatalf("answers = %v, want none", answers)
	}
	time.Sleep(100 * time.Millisecond)
	if asked.Load() != 0 {
		t.Fatalf("%d questions were sent", asked.Load())
	}
}

// timeEndsAfter is a context that says "time is over" only after the flag is
// set. Its channel never closes, so a question that is already in flight still
// gets its answer: the profile read ends successfully, and only then the time is
// over.
type timeEndsAfter struct {
	context.Context
	over *atomic.Bool
}

func (c timeEndsAfter) Err() error {
	if c.over.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

// An answer that is complete only after the time is over is not recorded.
func TestAnAnswerThatCompletesAfterTheTimeIsOverIsNotUsed(t *testing.T) {
	var over atomic.Bool
	session := profile(t, fakeCodex{BeforeResponse: func(method string) {
		if method == "thread/loaded/list" {
			over.Store(true)
		}
	}})
	ctx := timeEndsAfter{Context: t.Context(), over: &over}
	if answers := New(false, "fixture.json").LoadedChats(ctx, []model.Session{session}); len(answers) != 0 {
		t.Fatalf("answers = %v, want none", answers)
	}
	// The same question with the time still running is answered.
	over.Store(false)
	other := profile(t, fakeCodex{})
	if answers := New(false, "fixture.json").LoadedChats(ctx, []model.Session{other}); len(answers) != 1 {
		t.Fatalf("answers = %v, want one", answers)
	}
}

// A place that is taken at the same moment as the end of time is given back, and
// the caller gets no place. The context says "time is over" but its channel never
// closes, so the free place is the only ready case.
func TestAPlaceTakenAtTheEndOfTimeIsGivenBack(t *testing.T) {
	slots := make(chan struct{}, 1)
	var over atomic.Bool
	over.Store(true)
	ctx := timeEndsAfter{Context: t.Context(), over: &over}
	if takeSlot(ctx, slots) {
		t.Fatal("a place was given after the time was over")
	}
	if len(slots) != 0 {
		t.Fatalf("%d places stay taken", len(slots))
	}
}
