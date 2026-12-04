package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// offerWithFileTimeBehind sets the file time of a chat's offer to expires_at minus the time to
// live minus behind: the file time of an offer that a coarse kernel clock stamped a little before
// the time the writer used for expires_at.
func offerWithFileTimeBehind(t *testing.T, store Store, session model.Session, behind time.Duration) {
	t.Helper()
	path := listenOfferPath(store.dir, session.ID)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var offer listenOffer
	if err := json.Unmarshal(raw, &offer); err != nil {
		t.Fatal(err)
	}
	expires, err := time.Parse(time.RFC3339Nano, offer.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	written := expires.Add(-listenOfferTTL).Add(-behind)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
}

// The offers share the record rule of the calls (a file time a little behind the writer's clock
// must not make a new offer look expired). A fresh offer is taken at any such offset.
func TestAFreshOfferWhoseFileTimeIsBehindTheWritersClockIsTaken(t *testing.T) {
	for _, behind := range []time.Duration{time.Millisecond, 4 * time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second, 1500 * time.Millisecond, 3 * time.Second} {
		store := callStore(t)
		session := cursorSession(t, store)
		offerFor(t, store, session)
		offerWithFileTimeBehind(t, store, session, behind)
		lease, err := acquireByConversation(store, session)
		if err != nil {
			t.Fatalf("file time %v behind the writer's clock: %v", behind, err)
		}
		lease.Close(nil)
	}
}

// An offer that claims a longer life than the time to live is refused, and so is one whose file is
// older than the time to live plus the slack; one a little younger than that is taken.
func TestAnOfferIsRefusedForALongClaimAndForAnOldFile(t *testing.T) {
	for name, expires := range map[string]time.Time{
		"a minute more than the time to live": time.Now().Add(listenOfferTTL + time.Minute),
		"the year 2099":                       time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		store := callStore(t)
		session := cursorSession(t, store)
		record := callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: expires.UTC().Format(time.RFC3339Nano)}
		plantOffer(t, store, session.ID, offerOf(session, record))
		if _, err := acquireByConversation(store, session); model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "expired") {
			t.Fatalf("an offer that claims %s was taken: %v", name, err)
		}
	}
	for _, c := range []struct {
		age   time.Duration
		taken bool
	}{{listenOfferTTL + callClockSlack - 2*time.Second, true}, {listenOfferTTL + callClockSlack + 2*time.Second, false}, {time.Hour, false}} {
		store := callStore(t)
		session := cursorSession(t, store)
		offerFor(t, store, session)
		old := time.Now().Add(-c.age)
		if err := os.Chtimes(listenOfferPath(store.dir, session.ID), old, old); err != nil {
			t.Fatal(err)
		}
		lease, err := acquireByConversation(store, session)
		if c.taken {
			if err != nil {
				t.Fatalf("an offer file %v old was refused: %v", c.age, err)
			}
			lease.Close(nil)
			continue
		}
		if model.ErrorCodeOf(err) != model.CodeUnauthorized || !strings.Contains(err.Error(), "expired") {
			t.Fatalf("an offer file %v old was not refused as expired: %v", c.age, err)
		}
	}
}

// The edges of the three limits with the time to live of an offer (ten minutes).
func TestTheOfferLimitsAtTheirEdges(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Second)
	for _, c := range []struct {
		name    string
		expires time.Time
		mod     time.Time
		expired bool
	}{
		{"expires_at exactly one time to live ahead", now.Add(listenOfferTTL), fresh, false},
		{"expires_at one nanosecond further", now.Add(listenOfferTTL + time.Nanosecond), fresh, true},
		{"expires_at as far as a call would allow is too far for an offer", now.Add(callTTL + listenOfferTTL), fresh, true},
		{"file exactly the time to live and the slack old", now.Add(time.Second), now.Add(-listenOfferTTL - callClockSlack), false},
		{"file one nanosecond older", now.Add(time.Second), now.Add(-listenOfferTTL - callClockSlack - time.Nanosecond), true},
		{"expires_at is now", now, fresh, true},
	} {
		if got := callRecordExpired(c.expires, c.mod, now, listenOfferTTL); got != c.expired {
			t.Errorf("%s: expired %v, want %v", c.name, got, c.expired)
		}
	}
}

// Trimming the offers keeps an offer that taking one still accepts: only after the time to live plus
// the slack does an offer go.
func TestTrimmingOffersUsesTheSameAgeLimitAsTakingOne(t *testing.T) {
	dir := filepath.Join(t.TempDir(), listenOffersDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{
		"keep.json": listenOfferTTL + callClockSlack - 2*time.Second,
		"drop.json": listenOfferTTL + callClockSlack + 2*time.Second,
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := now.Add(-age)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	trimRecords(dir, now, listenOfferTTL, 1000)
	if _, err := os.Stat(filepath.Join(dir, "keep.json")); err != nil {
		t.Fatalf("an offer inside the time to live plus the slack was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop.json")); !os.IsNotExist(err) {
		t.Fatalf("an offer past the time to live plus the slack stayed: %v", err)
	}
}
