package model

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// admitSpaced sends n messages, message i from senders[i%len(senders)] at start+i*spacing, and
// returns the decision of the first one that is not admitted (or the zero value) with its index.
func admitSpaced(state *FloodState, limits FloodLimits, senders []string, n int, spacing time.Duration, start time.Time) (int, FloodAdmission) {
	for i := range n {
		decision := DecideFloodAdmission(*state, limits, senders[i%len(senders)], fmt.Sprintf("m%d", i), start.Add(time.Duration(i)*spacing))
		if decision.Code != "" || !decision.Changed {
			return i, decision
		}
		*state = decision.Next
	}
	return n, FloodAdmission{}
}

func TestARaisedLimitAdmitsMoreThanTheDefault(t *testing.T) {
	start := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		scope   string
		limits  FloodLimits
		senders []string
		spacing time.Duration
		over    int
		reason  string
	}{
		{"pair", FloodLimits{PairPerHour: 200, NameKeys: true}, []string{"a"}, 6 * time.Second, DefaultFloodPairPerHour, "pair hourly cap (200/hour, sends.per_pair_per_hour)"},
		{"inbound", FloodLimits{InboundPerHour: 600, NameKeys: true}, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}, 2 * time.Second, DefaultFloodInboundPerHour, "inbound hourly cap (600/hour, all senders, sends.per_receiver_per_hour)"},
		{"both at the maximum", FloodLimits{PairPerHour: MaxFloodPairPerHour, InboundPerHour: MaxFloodInboundPerHour, NameKeys: true}, []string{"a"}, 5500 * time.Millisecond, DefaultFloodPairPerHour, "pair hourly cap (600/hour, sends.per_pair_per_hour)"},
	} {
		t.Run(test.scope, func(t *testing.T) {
			limit := test.limits.PairPerHour
			if test.scope == "inbound" {
				limit = test.limits.InboundPerHour
			}
			state := NewFloodState(start)
			// The default would have refused at test.over; the raised limit admits up to its own size.
			if at, decision := admitSpaced(&state, test.limits, test.senders, limit, test.spacing, start); at != limit {
				t.Fatalf("refused at %d (the default is %d): %+v", at, test.over, decision)
			}
			if len(state.Recent) <= test.over {
				t.Fatalf("only %d arrivals on record", len(state.Recent))
			}
			next := DecideFloodAdmission(state, test.limits, test.senders[0], "over", start.Add(time.Duration(limit)*test.spacing))
			if next.Code != CodeRateLimited || next.Reason != test.reason {
				t.Fatalf("over the raised limit: %+v, want %q", next, test.reason)
			}
		})
	}
}

func TestWithoutASettingTheDefaultLimitsApplyAsBefore(t *testing.T) {
	start := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	state := NewFloodState(start)
	at, decision := admitSpaced(&state, FloodLimits{}, []string{"a"}, 200, 6*time.Second, start)
	if at != DefaultFloodPairPerHour || decision.Code != CodeRateLimited || decision.Reason != "pair hourly cap (120/hour)" {
		t.Fatalf("pair: refused at %d with %+v", at, decision)
	}
	state = NewFloodState(start)
	at, decision = admitSpaced(&state, FloodLimits{}, []string{"a", "b", "c", "d", "e"}, 500, 2*time.Second, start)
	if at != DefaultFloodInboundPerHour || decision.Code != CodeRateLimited || decision.Reason != "inbound hourly cap (400/hour, all senders)" {
		t.Fatalf("inbound: refused at %d with %+v", at, decision)
	}
}

func TestTheShortBucketsRefuseABurstAtEveryLimit(t *testing.T) {
	start := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	for _, limits := range []FloodLimits{{}, {PairPerHour: 1}, {PairPerHour: MaxFloodPairPerHour, InboundPerHour: MaxFloodInboundPerHour, NameKeys: true}} {
		state := NewFloodState(start)
		at, decision := admitSpaced(&state, limits, []string{"a"}, 100, 0, start)
		if limits.PairPerHour == 1 {
			// The hourly limit comes first when it is smaller than the burst.
			if at != 1 || !strings.Contains(decision.Reason, "pair hourly cap") {
				t.Fatalf("%+v: refused at %d with %+v", limits, at, decision)
			}
			continue
		}
		if want := "pair short bucket (12 burst, 12/minute refill)"; at != floodPairBurst || decision.Code != CodeRateLimited || decision.Reason != want {
			t.Fatalf("%+v: pair burst refused at %d with %+v, want %q", limits, at, decision, want)
		}
		state = NewFloodState(start)
		senders := make([]string, 100)
		for i := range senders {
			senders[i] = fmt.Sprintf("sender-%d", i)
		}
		at, decision = admitSpaced(&state, limits, senders, 100, 0, start)
		if want := "inbound short bucket (48 burst, 40/minute refill, all senders)"; at != floodInboundBurst || decision.Code != CodeRateLimited || decision.Reason != want {
			t.Fatalf("%+v: inbound burst refused at %d with %+v, want %q", limits, at, decision, want)
		}
	}
}

func TestOnlyANamedLimitCarriesTheKeyInItsReason(t *testing.T) {
	start := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	state := NewFloodState(start)
	admitEvery(t, &state, "a", 3, start)
	for _, test := range []struct {
		limits FloodLimits
		want   string
	}{
		{FloodLimits{PairPerHour: 2}, "pair hourly cap (2/hour)"},
		{FloodLimits{PairPerHour: 2, NameKeys: true}, "pair hourly cap (2/hour, sends.per_pair_per_hour)"},
		{FloodLimits{InboundPerHour: 2}, "inbound hourly cap (2/hour, all senders)"},
		{FloodLimits{InboundPerHour: 2, NameKeys: true}, "inbound hourly cap (2/hour, all senders, sends.per_receiver_per_hour)"},
	} {
		sender := "a"
		if test.limits.InboundPerHour != 0 {
			sender = "b"
		}
		if decision := DecideFloodAdmission(state, test.limits, sender, "next", start.Add(10*time.Minute)); decision.Reason != test.want {
			t.Fatalf("%+v: reason %q, want %q", test.limits, decision.Reason, test.want)
		}
	}
}
