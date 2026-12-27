package model

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// admitEvery spends n messages, one every minute from the given time.
func admitEvery(t *testing.T, state *FloodState, sender string, n int, from time.Time) {
	t.Helper()
	for i := range n {
		decision := DecideFloodAdmission(*state, FloodLimits{}, sender, fmt.Sprintf("%s-%d", sender, i), from.Add(time.Duration(i)*time.Minute))
		if decision.Code != "" || !decision.Changed {
			t.Fatalf("admission %s %d: %+v", sender, i, decision)
		}
		*state = decision.Next
	}
}

func TestALoweredPairLimitWaitsUntilEnoughArrivalsAreAnHourOld(t *testing.T) {
	start := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	state := NewFloodState(start)
	admitEvery(t, &state, "a", 10, start)
	limits := FloodLimits{PairPerHour: 4}
	now := start.Add(20 * time.Minute)
	decision := DecideFloodAdmission(state, limits, "a", "next", now)
	// Ten are on record and four are allowed: the seventh must age out.
	if want := start.Add(6*time.Minute + time.Hour); decision.Code != CodeRateLimited || !decision.RetryAt.Equal(want) || !strings.Contains(decision.Reason, "pair hourly cap (4/hour)") {
		t.Fatalf("%+v, want retry at %s", decision, want)
	}
	if early := DecideFloodAdmission(state, limits, "a", "next", decision.RetryAt.Add(-time.Nanosecond)); early.Code != CodeRateLimited {
		t.Fatalf("admitted before the retry time: %+v", early)
	}
	if onTime := DecideFloodAdmission(state, limits, "a", "next", decision.RetryAt); !onTime.Changed {
		t.Fatalf("refused at the retry time: %+v", onTime)
	}
	// An exact retry of an accepted message is still not a new message.
	if again := DecideFloodAdmission(state, limits, "a", "a-9", now); again.Code != "" || again.Changed {
		t.Fatalf("exact retry: %+v", again)
	}
	// Another sender is within its own limit.
	if other := DecideFloodAdmission(state, limits, "b", "first", now); !other.Changed || len(other.Next.Recent) != 11 {
		t.Fatalf("another sender: %+v", other)
	}
}

func TestALoweredInboundLimitKeepsTheStoredStateValid(t *testing.T) {
	start := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	state := NewFloodState(start)
	admitEvery(t, &state, "a", 10, start)
	decision := DecideFloodAdmission(state, FloodLimits{InboundPerHour: 3}, "b", "first", start.Add(15*time.Minute))
	if want := start.Add(7*time.Minute + time.Hour); decision.Code != CodeRateLimited || !decision.RetryAt.Equal(want) || !strings.Contains(decision.Reason, "inbound hourly cap (3/hour") {
		t.Fatalf("%+v, want retry at %s", decision, want)
	}
	if raised := DecideFloodAdmission(state, FloodLimits{}, "b", "first", start.Add(15*time.Minute)); !raised.Changed {
		t.Fatalf("the limit back at its default: %+v", raised)
	}
}

func TestWithBothHourlyLimitsReachedTheLaterTimeIsGiven(t *testing.T) {
	start := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	state := NewFloodState(start)
	admitEvery(t, &state, "a", 2, start)
	admitEvery(t, &state, "b", 3, start.Add(10*time.Minute))
	now := start.Add(20 * time.Minute)
	// Sender a: its two arrivals are the oldest. The pair limit frees first, the inbound one later.
	decision := DecideFloodAdmission(state, FloodLimits{PairPerHour: 2, InboundPerHour: 2}, "a", "next", now)
	if want := start.Add(11*time.Minute + time.Hour); !decision.RetryAt.Equal(want) || !strings.Contains(decision.Reason, "inbound hourly cap") {
		t.Fatalf("inbound is later: %+v, want %s", decision, want)
	}
	// Sender b: its own limit frees last.
	decision = DecideFloodAdmission(state, FloodLimits{PairPerHour: 1, InboundPerHour: 5}, "b", "next", now)
	if want := start.Add(12*time.Minute + time.Hour); !decision.RetryAt.Equal(want) || !strings.Contains(decision.Reason, "pair hourly cap") {
		t.Fatalf("pair is later: %+v, want %s", decision, want)
	}
}

func TestFloodLimitsOutOfRangeMeanTheDefault(t *testing.T) {
	want := FloodLimits{PairPerHour: DefaultFloodPairPerHour, InboundPerHour: DefaultFloodInboundPerHour}
	for _, limits := range []FloodLimits{{}, {PairPerHour: -1, InboundPerHour: -1}, {PairPerHour: MaxFloodPairPerHour + 1, InboundPerHour: MaxFloodInboundPerHour + 1}} {
		if got := limits.inRange(); got != want {
			t.Fatalf("%+v became %+v", limits, got)
		}
	}
	if want != (FloodLimits{PairPerHour: 120, InboundPerHour: 400}) {
		t.Fatalf("the defaults changed: %+v", want)
	}
	for _, limits := range []FloodLimits{{PairPerHour: 1, InboundPerHour: 400}, {PairPerHour: MaxFloodPairPerHour, InboundPerHour: MaxFloodInboundPerHour, NameKeys: true}} {
		if got := limits.inRange(); got != limits {
			t.Fatalf("a value in range changed: %+v became %+v", limits, got)
		}
	}
}
