package pluginfeed

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// seedHourlyArrivals records count arrivals of the last hour in the inbox quota, spread over
// the given number of senders; the first of them is the sender of the fixture.
func seedHourlyArrivals(t *testing.T, x inboxStorageFixture, count, senders int) {
	t.Helper()
	now := time.Now().UTC()
	ids := []string{model.DeriveUUID("zalki/flood/sender/v1", x.from.ID)}
	for len(ids) < senders {
		ids = append(ids, model.DeriveUUID("zalki/flood/sender/v1", model.NewUUID()))
	}
	index := x.index(t)
	index.Quota.Recent = nil
	for i := range count {
		at := now.Add(-time.Duration(count-i) * 5 * time.Second)
		index.Quota.Recent = append(index.Quota.Recent, model.FloodArrival{ID: model.NewUUID(), Sender: ids[i%len(ids)], At: at})
	}
	index.Quota.Inbound = model.FloodBucket{Tokens: 48, At: now.Add(-time.Second)}
	x.putIndex(t, index)
}

// A plugin inbox keeps the default hourly limits, whatever the owner sets for sessions.
func TestPluginInboxKeepsTheDefaultHourlyLimits(t *testing.T) {
	cases := []struct {
		name    string
		senders int
		count   int
		want    string
	}{
		{"one sender", 1, model.DefaultFloodPairPerHour, "pair hourly cap (120/hour)"},
		{"all senders", model.DefaultFloodInboundPerHour, model.DefaultFloodInboundPerHour, "inbound hourly cap (400/hour, all senders)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x := newInboxStorageFixture(t)
			if _, err := x.service.Send(context.Background(), x.request()); err != nil {
				t.Fatal(err)
			}
			seedHourlyArrivals(t, x, tc.count, tc.senders)
			_, err := x.service.Send(context.Background(), x.request())
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sends.per_") {
				t.Fatalf("the send after %d arrivals was not refused by the default limit %q without a setting name: %v", tc.count, tc.want, err)
			}
		})
	}
}
