package antigravity

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeProbe answers for a chat.
type fakeProbe struct {
	active, idle bool
	confirmed    map[string]bool
}

func (p *fakeProbe) Active() bool                    { return p.active }
func (p *fakeProbe) Idle() bool                      { return p.idle }
func (p *fakeProbe) Confirmed(messageID string) bool { return p.confirmed[messageID] }

type wakerFixture struct {
	waker   *Waker
	probe   *fakeProbe
	dir     string
	stopped []string
	now     time.Time
	slept   []time.Duration
}

func newWakerFixture(t *testing.T, body string) *wakerFixture {
	t.Helper()
	env, dir := fakeAgy(t, body)
	f := &wakerFixture{probe: &fakeProbe{active: true, idle: true, confirmed: map[string]bool{}}, dir: dir, now: time.Unix(1_800_000_000, 0)}
	f.waker = NewWaker(env, f.probe, func(reason string) { f.stopped = append(f.stopped, reason) })
	f.waker.Now = func() time.Time { return f.now }
	f.waker.Sleep = func(d time.Duration) { f.slept = append(f.slept, d) }
	return f
}

func (f *wakerFixture) calls(t *testing.T) int {
	t.Helper()
	return callCount(t, f.dir)
}

func TestAChatThatIsNotOnScreenIsNeverWoken(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	f.probe.active = false
	if err := f.waker.Wake(context.Background(), "m1"); !errors.Is(err, errNotOnScreen) || f.calls(t) != 0 {
		t.Fatalf("err %v, %d calls", err, f.calls(t))
	}
	if len(f.stopped) != 0 {
		t.Fatalf("the helper stopped for a chat that is only not on screen: %v", f.stopped)
	}
	f.probe.active = true
	if err := f.waker.Wake(context.Background(), "m2"); err != nil || f.calls(t) != 1 {
		t.Fatalf("the chat on screen again was not woken: %v, %d calls", err, f.calls(t))
	}
}

func TestABusyChatIsNotWoken(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	f.probe.idle = false
	if err := f.waker.Wake(context.Background(), "m1"); !errors.Is(err, errBusy) || f.calls(t) != 0 {
		t.Fatalf("err %v, %d calls", err, f.calls(t))
	}
}

func TestWakesWithinFiveSecondsAreMergedAndLaterOnesAreNot(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	ctx := context.Background()
	if err := f.waker.Wake(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	f.probe.confirmed["m1"] = true
	f.now = f.now.Add(4 * time.Second)
	if err := f.waker.Wake(ctx, "m2"); err != nil || f.calls(t) != 1 {
		t.Fatalf("a wake inside the window: %v, %d calls", err, f.calls(t))
	}
	f.now = f.now.Add(2 * time.Second)
	if err := f.waker.Wake(ctx, "m3"); err != nil || f.calls(t) != 2 {
		t.Fatalf("a wake after the window: %v, %d calls", err, f.calls(t))
	}
}

func TestAtMostTwentyWakesAnHour(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	ctx := context.Background()
	for i := range 25 {
		f.now = f.now.Add(10 * time.Second)
		id := string(rune('a' + i))
		f.probe.confirmed[id] = true
		err := f.waker.Wake(ctx, id)
		if i < wakesPerHour && err != nil || i >= wakesPerHour && !errors.Is(err, errCapped) {
			t.Fatalf("wake %d: %v", i, err)
		}
	}
	if f.calls(t) != wakesPerHour {
		t.Fatalf("%d calls, want %d", f.calls(t), wakesPerHour)
	}
	f.now = f.now.Add(61 * time.Minute)
	if err := f.waker.Wake(ctx, "later"); err != nil {
		t.Fatalf("the cap did not end after an hour: %v", err)
	}
}

func TestTwoUnansweredWakesInARowDisarmTheHelper(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	ctx := context.Background()
	for _, id := range []string{"m1", "m2"} {
		f.now = f.now.Add(10 * time.Second)
		if err := f.waker.Wake(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	f.now = f.now.Add(10 * time.Second)
	if err := f.waker.Wake(ctx, "m3"); err == nil || len(f.stopped) != 1 || f.stopped[0] != ReasonUnknown || f.calls(t) != 2 {
		t.Fatalf("err %v, stopped %v, %d calls", err, f.stopped, f.calls(t))
	}
}

func TestAnAnsweredWakeClearsTheCount(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	ctx := context.Background()
	for _, id := range []string{"m1", "m2", "m3", "m4", "m5"} {
		f.now = f.now.Add(10 * time.Second)
		if err := f.waker.Wake(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		// Every second wake is answered: never two misses in a row.
		f.probe.confirmed[id] = id == "m2" || id == "m4"
	}
	if len(f.stopped) != 0 {
		t.Fatalf("the helper stopped although wakes were answered in between: %v", f.stopped)
	}
}

func TestAServerThatRefusedTheConnectionIsTriedOnceMoreAndThenTheHelperStops(t *testing.T) {
	f := newWakerFixture(t, "echo 'connect: connection refused' >&2; exit 1")
	if err := f.waker.Wake(context.Background(), "m1"); err == nil || f.calls(t) != 2 {
		t.Fatalf("err %v, %d calls", err, f.calls(t))
	}
	if len(f.stopped) != 1 || f.stopped[0] != ReasonGone || len(f.slept) != 1 || f.slept[0] != retryAfterGone {
		t.Fatalf("stopped %v, slept %v", f.stopped, f.slept)
	}
}

func TestAWrongPlaceStopsTheHelperAtOnceWithItsReason(t *testing.T) {
	for _, test := range []struct{ body, reason string }{
		{"echo 'operation not permitted' >&2; exit 1", ReasonSandbox},
		{"echo 'missing CSRF token' >&2; exit 1", ReasonNoConnection},
	} {
		f := newWakerFixture(t, test.body)
		if err := f.waker.Wake(context.Background(), "m1"); err == nil || f.calls(t) != 1 || len(f.stopped) != 1 || f.stopped[0] != test.reason || len(f.slept) != 0 {
			t.Fatalf("%q: err %v, %d calls, stopped %v", test.reason, err, f.calls(t), f.stopped)
		}
	}
}

func TestAnUnknownAnswerIsNotAWakeAndCountsAsUnanswered(t *testing.T) {
	f := newWakerFixture(t, "echo 'something new' >&2; exit 3")
	ctx := context.Background()
	for _, id := range []string{"m1", "m2", "m3"} {
		f.now = f.now.Add(10 * time.Second)
		if err := f.waker.Wake(ctx, id); err == nil {
			t.Fatalf("%s: an unknown answer was taken for a wake", id)
		}
	}
	if len(f.stopped) != 1 || f.stopped[0] != ReasonUnknown {
		t.Fatalf("stopped %v", f.stopped)
	}
}

func TestTheHourlyWakeLimitCanBeSet(t *testing.T) {
	f := newWakerFixture(t, "exit 0")
	f.waker.PerHour = 2
	for i, want := range []error{nil, nil, errCapped} {
		f.now = f.now.Add(10 * time.Second)
		id := string(rune('a' + i))
		f.probe.confirmed[id] = true
		if err := f.waker.Wake(context.Background(), id); !errors.Is(err, want) {
			t.Fatalf("wake %d: %v", i, err)
		}
	}
	if f.calls(t) != 2 {
		t.Fatalf("%d calls", f.calls(t))
	}
}
