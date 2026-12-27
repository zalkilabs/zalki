package bus

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestARaisedSendLimitPassesTheDefaultInAnHour(t *testing.T) {
	for _, test := range []struct {
		name   string
		limits model.FloodLimits
		passes int
	}{
		{"no setting", model.FloodLimits{}, model.DefaultFloodPairPerHour},
		{"raised", model.FloodLimits{PairPerHour: 200}, 200},
		{"at the maximum", model.FloodLimits{PairPerHour: model.MaxFloodPairPerHour, InboundPerHour: model.MaxFloodInboundPerHour}, model.MaxFloodPairPerHour},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := fixtureStore(t)
			store.sendLimits = test.limits
			msg := floodMessage()
			now := time.Now().UTC()
			// One message every 5.5 s stays inside the short bucket (12 a minute) and inside one hour at 600.
			for i := range test.passes {
				msg.ID = newID()
				if err := spendFlood(store, msg, now.Add(time.Duration(i)*5500*time.Millisecond)); err != nil {
					t.Fatalf("message %d of %d: %v", i+1, test.passes, err)
				}
			}
			msg.ID = newID()
			err := spendFlood(store, msg, now.Add(time.Duration(test.passes)*5500*time.Millisecond))
			if model.ErrorCodeOf(err) != model.CodeRateLimited || !strings.Contains(err.Error(), fmt.Sprintf("pair hourly cap (%d/hour)", test.passes)) {
				t.Fatalf("message %d: %v", test.passes+1, err)
			}
		})
	}
}

func TestTheShortBucketRefusesABurstAtTheLargestLimits(t *testing.T) {
	store := fixtureStore(t)
	store.sendLimits = model.FloodLimits{PairPerHour: model.MaxFloodPairPerHour, InboundPerHour: model.MaxFloodInboundPerHour}
	msg := floodMessage()
	now := time.Now().UTC()
	var err error
	for i := 0; i < 20 && err == nil; i++ {
		msg.ID = newID()
		err = spendFlood(store, msg, now)
	}
	if model.ErrorCodeOf(err) != model.CodeRateLimited || !strings.Contains(err.Error(), "pair short bucket") {
		t.Fatal("a burst passed the short bucket", err)
	}
}

// The quota of one receiver is one state record with every arrival of the last hour. A record over
// the state file limit is refused at write time, so the largest limits must leave room for the
// largest record: every arrival at the receiver maximum, the longest ids, the widest time text
// and a bucket for more senders than the inbound bucket lets in within one minute.
func TestTheLargestQuotaRecordFitsTheStateFileLimit(t *testing.T) {
	store := fixtureStore(t)
	zone := time.FixedZone("", -(11*3600 + 30*60))
	now := time.Date(2026, 12, 27, 23, 59, 59, 999999999, zone)
	record := floodRecord{Schema: 1, Target: "cursor:" + newID(), Inbound: model.FloodBucket{Tokens: 47.666666666666664, At: now}, Senders: map[string]model.FloodBucket{}}
	for range 100 {
		record.Senders[derivedID("zalki/flood/sender/v1", newID())] = model.FloodBucket{Tokens: 11.666666666666666, At: now}
	}
	for range model.MaxFloodInboundPerHour {
		record.Recent = append(record.Recent, model.FloodArrival{ID: newID(), Sender: derivedID("zalki/flood/sender/v1", newID()), At: now})
	}
	encoded, err := encodeStateJSON(record)
	if err != nil {
		t.Fatalf("a quota record with %d arrivals is refused: %v", len(record.Recent), err)
	}
	path, err := store.floodPath(record.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.saveFloodState(path, record); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadFloodState(path, record.Target, now)
	if err != nil || len(loaded.Recent) != model.MaxFloodInboundPerHour {
		t.Fatalf("the largest record did not load: %d arrivals, %v", len(loaded.Recent), err)
	}
	t.Logf("largest quota record: %d bytes of %d", len(encoded), maxStateFileBytes)
}
