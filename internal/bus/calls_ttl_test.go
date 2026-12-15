package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A client whose hook runs before a slow prompt declares a longer record time.
type callSlowClaudeStub struct{ stubClaudeAdapter }

func (callSlowClaudeStub) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "claudecode/toolUseId", RecordTTL: 15 * time.Minute}
}

func slowStore(t *testing.T) Store {
	t.Helper()
	registry, err := agent.NewRegistry(callCodexStub{}, callSlowClaudeStub{}, stubCursorAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	return StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
}

func recordedExpiry(t *testing.T, store Store, callID string) time.Time {
	t.Helper()
	raw, err := os.ReadFile(callPath(store.dir, callID))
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
	return expires
}

func TestARecordLivesTheTimeOfItsClientsCallSource(t *testing.T) {
	store := slowStore(t)
	slow, _ := register(t, store, "claude")
	fast := codexSession(t, store)
	if err := calls(store).record(slow.ID, "slow-1", false); err != nil {
		t.Fatal(err)
	}
	if err := calls(store).record(fast.ID, "fast-1", false); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(recordedExpiry(t, store, "slow-1")); left < 14*time.Minute || left > 15*time.Minute+time.Second {
		t.Fatalf("a record of the slow client lives %s, want about 15 minutes", left)
	}
	if left := time.Until(recordedExpiry(t, store, "fast-1")); left < time.Minute || left > callTTL+time.Second {
		t.Fatalf("a record of the other client lives %s, want about 2 minutes", left)
	}
}

func TestARecordOfTheSlowClientIsReadAfterTenMinutesButNotAfterTwenty(t *testing.T) {
	store := slowStore(t)
	session, _ := register(t, store, "claude")
	for name, test := range map[string]struct {
		written time.Duration
		lives   time.Duration
		ok      bool
	}{"ten minutes old": {10 * time.Minute, 15 * time.Minute, true}, "twenty minutes old": {20 * time.Minute, 15 * time.Minute, false}} {
		expires := time.Now().Add(test.lives - test.written).UTC().Format(time.RFC3339Nano)
		writeCall(t, store, name, `{"actor":"`+session.ID+`","generation":"`+session.Generation+`","expires_at":"`+expires+`"}`+"\n")
		past := time.Now().Add(-test.written)
		if err := os.Chtimes(callPath(store.dir, name), past, past); err != nil {
			t.Fatal(err)
		}
		grant, _, err := calls(store).attest(map[string]any{"claudecode/toolUseId": name})
		if (err == nil) != test.ok {
			t.Fatalf("%s: err %v, want accepted %v", name, err, test.ok)
		}
		if err == nil {
			grant.Release()
		}
	}
}

func TestARecordIsNotCutAtTwoMinutesWhenTheSourceNeedsMore(t *testing.T) {
	// The default source cuts a record at the cap of its own time: a record that claims more than two minutes after it was written is refused.
	store := callStore(t)
	session := codexSession(t, store)
	expires := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339Nano)
	writeCall(t, store, "long-claim", `{"actor":"`+session.ID+`","generation":"`+session.Generation+`","expires_at":"`+expires+`"}`+"\n")
	if _, _, err := calls(store).attest(codexMeta("long-claim", session)); model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a record of a two-minute source claimed ten minutes and was accepted: %v", err)
	}
}

func TestTrimmingKeepsARecordOfTheSlowClientLongerThanTwoMinutes(t *testing.T) {
	store := slowStore(t)
	session, _ := register(t, store, "claude")
	dir := filepath.Join(store.dir, callsDir)
	if err := calls(store).record(session.ID, "ten", false); err != nil {
		t.Fatal(err)
	}
	if err := calls(store).record(session.ID, "twenty", false); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{"ten": 10 * time.Minute, "twenty": 20 * time.Minute} {
		past := time.Now().Add(-age)
		if err := os.Chtimes(callPath(store.dir, name), past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err := calls(store).record(session.ID, "new", false); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if len(names) != 2 || !contains(names, filepath.Base(callPath(store.dir, "ten"))) || contains(names, filepath.Base(callPath(store.dir, "twenty"))) {
		t.Fatalf("records after trimming: %s", strings.Join(names, " "))
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
