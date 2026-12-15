package bus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// recordWithFileTimeBehind reads expires_at of a call record and sets the file time of the record
// to expires_at minus the time to live minus behind: the file time of a record that the kernel
// stamped with a coarse clock, so that it is a little earlier than the time the writer used.
func recordWithFileTimeBehind(t *testing.T, store Store, callID string, behind time.Duration) {
	t.Helper()
	path := callPath(store.dir, callID)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record callRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	expires, err := time.Parse(time.RFC3339Nano, record.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	written := expires.Add(-callTTL).Add(-behind)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
}

// On Linux the kernel stamps a file with a coarse clock that can be a few milliseconds behind
// time.Now(), and the writer takes expires_at from time.Now() before it writes. A brand-new
// record then looked expired (expires_at later than file time + time to live) and every call
// of a client-identified chat was refused. This test makes the file time earlier than the
// writer's time on any system.
func TestAFreshRecordWhoseFileTimeIsBehindTheWritersClockIsAccepted(t *testing.T) {
	for _, behind := range []time.Duration{time.Millisecond, 4 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond, 100 * time.Millisecond, time.Second, 1500 * time.Millisecond, 3 * time.Second} {
		store := callStore(t)
		session := codexSession(t, store)
		if err := calls(store).record(session.ID, "call-behind", false); err != nil {
			t.Fatal(err)
		}
		recordWithFileTimeBehind(t, store, "call-behind", behind)
		grant, attested, err := calls(store).attest(codexMeta("call-behind", session))
		if err != nil || !attested {
			t.Fatalf("file time %v behind the writer's clock: attested %v, err %v", behind, attested, err)
		}
		grant.Release()
	}
}

// The three limits of takeCall at their exact edges, with a fixed clock.
func TestTheCallRecordLimitsAtTheirEdges(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Second)
	cases := []struct {
		name    string
		expires time.Time
		mod     time.Time
		expired bool
	}{
		{"fresh record", now.Add(callTTL - time.Second), fresh, false},
		{"expires_at exactly one time to live ahead", now.Add(callTTL), fresh, false},
		{"expires_at one nanosecond further (a forged record)", now.Add(callTTL + time.Nanosecond), fresh, true},
		{"expires_at far in the future (a forged record)", now.Add(24 * time.Hour), fresh, true},
		{"expires_at is now", now, fresh, true},
		{"expires_at one nanosecond ahead", now.Add(time.Nanosecond), fresh, false},
		{"file exactly the time to live and the slack old", now.Add(time.Second), now.Add(-callTTL - callClockSlack), false},
		{"file one nanosecond older", now.Add(time.Second), now.Add(-callTTL - callClockSlack - time.Nanosecond), true},
		{"file time a little in the future", now.Add(time.Second), now.Add(time.Minute), false},
	}
	for _, c := range cases {
		if got := callRecordExpired(c.expires, c.mod, now, callTTL); got != c.expired {
			t.Errorf("%s: expired %v, want %v", c.name, got, c.expired)
		}
	}
}

// A record file older than the time to live plus the slack is refused whatever expires_at says;
// one a little younger still works. This is how the age of the file caps the life of a record.
func TestARecordIsRefusedWhenItsFileIsOlderThanTheTimeToLivePlusTheSlack(t *testing.T) {
	for _, c := range []struct {
		age  time.Duration
		want bool
	}{{callTTL + callClockSlack - 2*time.Second, true}, {callTTL + callClockSlack + 2*time.Second, false}, {10 * time.Minute, false}} {
		store := callStore(t)
		session := codexSession(t, store)
		if err := calls(store).record(session.ID, "call-aged", false); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-c.age)
		if err := os.Chtimes(callPath(store.dir, "call-aged"), old, old); err != nil {
			t.Fatal(err)
		}
		grant, attested, err := calls(store).attest(codexMeta("call-aged", session))
		if c.want {
			if err != nil || !attested {
				t.Fatalf("a record %v old was refused: %v", c.age, err)
			}
			grant.Release()
			continue
		}
		var coded *model.Error
		if err == nil || !errors.As(err, &coded) || coded.Code != model.CodeUnauthorized {
			t.Fatalf("a record %v old was not refused as expired: %v", c.age, err)
		}
	}
}

// A hand-written record whose expires_at is far in the future is refused, even with a fresh file.
func TestARecordThatClaimsALongLifeIsRefused(t *testing.T) {
	store := callStore(t)
	session := codexSession(t, store)
	if err := calls(store).record(session.ID, "call-forged", false); err != nil {
		t.Fatal(err)
	}
	for name, expires := range map[string]time.Time{
		"a minute more than the time to live": time.Now().Add(callTTL + time.Minute),
		"the year 2099":                       time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		record := callRecord{Actor: session.ID, Generation: session.Generation, ExpiresAt: expires.UTC().Format(time.RFC3339Nano)}
		encoded, _ := json.Marshal(record)
		if err := os.WriteFile(callPath(store.dir, "call-forged"), append(encoded, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := calls(store).attest(codexMeta("call-forged", session)); err == nil {
			t.Fatalf("a record that claims %s was accepted", name)
		}
		if err := calls(store).record(session.ID, "call-forged", false); err != nil { // a fresh record for the next round
			t.Fatal(err)
		}
	}
}

// Trimming keeps a record that takeCall still accepts: it removes one only after the time to
// live plus the slack.
func TestTrimmingUsesTheSameAgeLimitAsTakingARecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "calls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{
		"keep.json": callTTL + callClockSlack - 2*time.Second,
		"drop.json": callTTL + callClockSlack + 2*time.Second,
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
	trimCalls(dir, now, callTTL)
	if _, err := os.Stat(filepath.Join(dir, "keep.json")); err != nil {
		t.Fatalf("a record inside the time to live plus the slack was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop.json")); !os.IsNotExist(err) {
		t.Fatalf("a record past the time to live plus the slack stayed: %v", err)
	}
}

// The slack is a few seconds: a file a little more than the time to live old works, one much
// older does not. The numbers here are written out, so the test fails if the constant changes
// to something that would let a record live much longer, or shorter than the clock needs.
func TestTheClockSlackIsAFewSeconds(t *testing.T) {
	if callClockSlack < 3*time.Second || callClockSlack > 10*time.Second {
		t.Fatalf("the slack is %v, want between 3 s and 10 s", callClockSlack)
	}
	for _, c := range []struct {
		age  time.Duration
		want bool
	}{{2*time.Minute + 3*time.Second, true}, {2*time.Minute + 11*time.Second, false}} {
		if got := !callRecordExpired(time.Now().Add(time.Second), time.Now().Add(-c.age), time.Now(), callTTL); got != c.want {
			t.Errorf("a record file %v old: usable %v, want %v", c.age, got, c.want)
		}
	}
}
