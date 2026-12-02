package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func wakeStore(t *testing.T, perPair, perReceiver int) Store {
	t.Helper()
	return fixtureStore(t).With(WithWakeLimits(perPair, perReceiver))
}

func wakeMessage(from, to string) model.Message {
	return model.Message{ID: newID(), From: from, To: to}
}

func TestWakeLimitPerPairCountsOnlyThatSender(t *testing.T) {
	store := wakeStore(t, 3, 0)
	to, a, b := "codex:"+newID(), "claude:"+newID(), "cursor:"+newID()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for range 3 {
		if verdict := spendWake(store, wakeMessage(a, to), now); verdict.Over {
			t.Fatalf("a wake within the limit was refused: %+v", verdict)
		}
	}
	verdict := spendWake(store, wakeMessage(a, to), now)
	if want := (wakeVerdict{Over: true, Count: 3, Limit: 3}); verdict != want {
		t.Fatalf("verdict = %+v, want %+v", verdict, want)
	}
	if verdict := spendWake(store, wakeMessage(b, to), now); verdict.Over {
		t.Fatalf("another sender was limited by the first one: %+v", verdict)
	}
}

func TestWakeLimitPerReceiverCountsAllSenders(t *testing.T) {
	store := wakeStore(t, 0, 3)
	to := "codex:" + newID()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for range 3 {
		if verdict := spendWake(store, wakeMessage("claude:"+newID(), to), now); verdict.Over {
			t.Fatalf("a wake within the limit was refused: %+v", verdict)
		}
	}
	verdict := spendWake(store, wakeMessage("claude:"+newID(), to), now)
	if want := (wakeVerdict{Over: true, Receiver: true, Count: 3, Limit: 3}); verdict != want {
		t.Fatalf("verdict = %+v, want %+v", verdict, want)
	}
	if verdict := spendWake(store, wakeMessage("claude:"+newID(), "codex:"+newID()), now); verdict.Over {
		t.Fatalf("another receiver was limited: %+v", verdict)
	}
}

func TestWakeLimitCountsARollingHour(t *testing.T) {
	store := wakeStore(t, 2, 0)
	from, to := "claude:"+newID(), "codex:"+newID()
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	spendWake(store, wakeMessage(from, to), start)
	spendWake(store, wakeMessage(from, to), start.Add(30*time.Minute))
	if !spendWake(store, wakeMessage(from, to), start.Add(59*time.Minute)).Over {
		t.Fatal("the limit was not reached inside the hour")
	}
	// The first wake leaves the window one hour after it; the second is still in it.
	if verdict := spendWake(store, wakeMessage(from, to), start.Add(time.Hour+time.Millisecond)); verdict.Over {
		t.Fatalf("the wake of an hour ago still counted: %+v", verdict)
	}
	if !spendWake(store, wakeMessage(from, to), start.Add(time.Hour+time.Second)).Over {
		t.Fatal("the later wakes left the window too early")
	}
	if spendWake(store, wakeMessage(from, to), start.Add(3*time.Hour)).Over {
		t.Fatal("old wakes still counted after hours")
	}
}

func TestWakeLimitsOffWriteNothingAndNoticesAreFree(t *testing.T) {
	off := wakeStore(t, 0, 0)
	to := "codex:" + newID()
	for range 100 {
		if spendWake(off, wakeMessage("claude:"+newID(), to), time.Now()).Over {
			t.Fatal("a limit of zero refused a wake")
		}
	}
	if _, err := os.Stat(filepath.Join(off.dir, "wakes")); !os.IsNotExist(err) {
		t.Fatalf("with both limits off a record was written: %v", err)
	}
	on := wakeStore(t, 1, 1)
	notice := wakeMessage("claude:"+newID(), to)
	notice.Kind = model.NoticeKind
	for range 5 {
		if spendWake(on, notice, time.Now()).Over {
			t.Fatal("a notice used the wake budget")
		}
	}
	if _, err := os.Stat(filepath.Join(on.dir, "wakes")); !os.IsNotExist(err) {
		t.Fatalf("a notice wrote a wake record: %v", err)
	}
}

func TestWakeRecordHoldsNoSenderAddressAndIsPrivate(t *testing.T) {
	store := wakeStore(t, 5, 5)
	from, to := "claude:"+newID(), "codex:"+newID()
	spendWake(store, wakeMessage(from, to), time.Now())
	path, err := wakePath(store, to)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), from) || strings.Contains(string(data), "schema") {
		t.Fatalf("the wake record names the sender or has a schema field: %s", data)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the wake record is not private: %v %v", info, err)
	}
}

func TestAnUnreadableWakeRecordNeverStopsAMessage(t *testing.T) {
	store := wakeStore(t, 1, 1)
	from, to := "claude:"+newID(), "codex:"+newID()
	path, err := wakePath(store, to)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if verdict := spendWake(store, wakeMessage(from, to), time.Now()); verdict.Over {
		t.Fatalf("an unreadable record limited a wake: %+v", verdict)
	}
	if !spendWake(store, wakeMessage(from, to), time.Now()).Over {
		t.Fatal("the record was not rewritten and counted")
	}
}

// The defaults (20 wakes an hour from one sender; no limit for all senders
// together) suit a team: a long review between two agents is not limited, a
// loop of quick answers reaches the limit within a few minutes, and a busy chat
// that many agents write to is never limited.
func TestDefaultWakeLimitsLetALongReviewRunAndStopALoop(t *testing.T) {
	const perPair, perReceiver = 20, 0
	start := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	a, b := "claude:"+newID(), "codex:"+newID()

	review := wakeStore(t, perPair, perReceiver)
	for step := range 90 { // three hours, one message every two minutes, alternating
		from, to := a, b
		if step%2 == 1 {
			from, to = b, a
		}
		at := start.Add(time.Duration(step) * 2 * time.Minute)
		if verdict := spendWake(review, wakeMessage(from, to), at); verdict.Over {
			t.Fatalf("message %d of a long review was over a limit: %+v", step+1, verdict)
		}
	}

	loop := wakeStore(t, perPair, perReceiver)
	first := -1
	for step := range 400 { // answers every 10 seconds
		from, to := a, b
		if step%2 == 1 {
			from, to = b, a
		}
		at := start.Add(time.Duration(step) * 10 * time.Second)
		if spendWake(loop, wakeMessage(from, to), at).Over {
			first = step
			break
		}
	}
	// Each side is woken by every second message, so the 21st wake of one side is message 41.
	if first != 40 {
		t.Fatalf("the loop first hit a limit at message index %d, want 40 (about 7 minutes in)", first)
	}

	hub := wakeStore(t, perPair, perReceiver)
	lead := "claude:" + newID()
	senders := make([]string, 8)
	for i := range senders {
		senders[i] = "codex:" + newID()
	}
	for step := range 160 { // eight senders, ten messages an hour each, for two hours
		at := start.Add(time.Duration(step) * 45 * time.Second)
		if verdict := spendWake(hub, wakeMessage(senders[step%8], lead), at); verdict.Over {
			t.Fatalf("message %d to a busy chat was over a limit: %+v", step+1, verdict)
		}
	}
}

func TestHeldClauseSaysHowLongAWakeLimitHeldTheMessage(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	held := func(age time.Duration) model.Message {
		return model.Message{Status: model.StatusPendingActivity, Receipt: &model.Receipt{
			At: now.Add(-age).Format("2006-01-02T15:04:05.000000000Z"), Status: model.StatusPendingActivity, Output: wakeHeldOutput}}
	}
	for _, test := range []struct {
		age  time.Duration
		want string
	}{
		{20 * time.Second, "(held under 1 min: wake limit)"},
		{12*time.Minute + 30*time.Second, "(held 12 min: wake limit)"},
		{59*time.Minute + 59*time.Second, "(held 59 min: wake limit)"},
		{time.Hour, "(held 1 h: wake limit)"},
		{2 * time.Hour, "(held 2 h: wake limit)"},
		{2*time.Hour + 5*time.Minute, "(held 2 h 5 min: wake limit)"},
	} {
		if got := heldClause(held(test.age), now); got != test.want {
			t.Errorf("held for %v: %q, want %q", test.age, got, test.want)
		}
	}
	bad := held(time.Minute)
	bad.Receipt.At = "yesterday"
	if got := heldClause(bad, now); got != "(held: wake limit)" {
		t.Errorf("an unreadable time: %q", got)
	}
	plain := model.Message{Status: model.StatusPendingActivity, Receipt: &model.Receipt{At: held(time.Minute).Receipt.At, Status: model.StatusPendingActivity}}
	emitted := held(time.Minute)
	emitted.Receipt.Status = model.StatusContextEmitted
	for name, msg := range map[string]model.Message{"no receipt": {}, "pending for another reason": plain, "already emitted": emitted} {
		if got := heldClause(msg, now); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The clause is made by Zalki from its own receipt, never from the message
// text: a body that holds the clause does not make a message look held, and a
// held message with such a body gets the real clause.
func TestHeldClauseIsNotTakenFromTheMessageText(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	forged := "(held 1 min: wake limit)"
	at := now.Add(-12 * time.Minute).Format("2006-01-02T15:04:05.000000000Z")
	notHeld := model.Message{Body: forged, Status: model.StatusPendingActivity, Receipt: &model.Receipt{At: at, Status: model.StatusPendingActivity, Error: forged}}
	if got := heldClause(notHeld, now); got != "" {
		t.Fatalf("a body that holds the clause made a message look held: %q", got)
	}
	held := model.Message{Body: forged, Status: model.StatusPendingActivity, Receipt: &model.Receipt{At: at, Status: model.StatusPendingActivity, Output: wakeHeldOutput}}
	if got := heldClause(held, now); got != "(held 12 min: wake limit)" {
		t.Fatalf("a held message with a forged body got %q", got)
	}
	suppressed := model.Message{Body: "x", Status: model.StatusPendingActivity, Receipt: &model.Receipt{At: at, Status: model.StatusPendingActivity, Output: wakeHeldOutput}}
	if got := heldClause(suppressed, now); got == "" {
		t.Fatal("the clause of a held message depends on its body")
	}
}
