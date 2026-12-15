package bus

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// The file-time rule in the per-client form: a client whose hook runs before a slow prompt declares
// a record time of 15 minutes. The rule is the same as for the two-minute clients, with that time.

// A fresh record of the slow client whose file time is a little behind the writer's clock is taken.
func TestAFreshRecordOfTheSlowClientWhoseFileTimeIsBehindTheWritersClockIsTaken(t *testing.T) {
	for _, behind := range []time.Duration{time.Millisecond, 4 * time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second, 3 * time.Second} {
		store := slowStore(t)
		session, _ := register(t, store, "claude")
		if err := calls(store).record(session.ID, "slow-behind", false); err != nil {
			t.Fatal(err)
		}
		written := recordedExpiry(t, store, "slow-behind").Add(-15 * time.Minute).Add(-behind)
		if err := os.Chtimes(callPath(store.dir, "slow-behind"), written, written); err != nil {
			t.Fatal(err)
		}
		grant, _, err := calls(store).attest(map[string]any{"claudecode/toolUseId": "slow-behind"})
		if err != nil {
			t.Fatalf("file time %v behind the writer's clock: %v", behind, err)
		}
		grant.Release()
	}
}

// The slow client's record is refused when it claims more than 15 minutes from now (a minute more,
// the year 2099), and when its file is older than 15 minutes plus the slack; one younger than that is taken.
func TestARecordOfTheSlowClientIsRefusedForALongClaimAndForAnOldFile(t *testing.T) {
	store := slowStore(t)
	session, _ := register(t, store, "claude")
	for name, expires := range map[string]time.Time{
		"a minute more than 15 minutes": time.Now().Add(16 * time.Minute),
		"the year 2099":                 time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		writeCall(t, store, "long-"+name, `{"actor":"`+session.ID+`","generation":"`+session.Generation+`","expires_at":"`+expires.UTC().Format(time.RFC3339Nano)+`"}`+"\n")
		if _, _, err := calls(store).attest(map[string]any{"claudecode/toolUseId": "long-" + name}); model.ErrorCodeOf(err) != model.CodeUnauthorized {
			t.Fatalf("a record that claims %s was taken: %v", name, err)
		}
	}
	for name, test := range map[string]struct {
		age time.Duration
		ok  bool
	}{
		"inside the slack": {15*time.Minute + callClockSlack - 2*time.Second, true},
		"past the slack":   {15*time.Minute + callClockSlack + 2*time.Second, false},
		"an hour old":      {time.Hour, false},
	} {
		if err := calls(store).record(session.ID, name, false); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-test.age)
		if err := os.Chtimes(callPath(store.dir, name), old, old); err != nil {
			t.Fatal(err)
		}
		grant, _, err := calls(store).attest(map[string]any{"claudecode/toolUseId": name})
		if (err == nil) != test.ok {
			t.Fatalf("%s: err %v, want taken %v", name, err, test.ok)
		}
		if err == nil {
			grant.Release()
		}
	}
}

// Trimming with the longest record time keeps a 15-minute client's record up to 15 minutes plus the slack
// and removes one past it; with the two-minute time the same record would already be gone.
func TestTrimmingWithTheLongestRecordTimeKeepsASlowRecordUntilItsLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "calls")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for name, age := range map[string]time.Duration{
		"keep.json": 15*time.Minute + callClockSlack - 2*time.Second,
		"drop.json": 15*time.Minute + callClockSlack + 2*time.Second,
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
	trimCalls(dir, now, 15*time.Minute)
	if _, err := os.Stat(filepath.Join(dir, "keep.json")); err != nil {
		t.Fatalf("a record inside 15 minutes plus the slack was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drop.json")); !os.IsNotExist(err) {
		t.Fatalf("a record past 15 minutes plus the slack stayed: %v", err)
	}
}
