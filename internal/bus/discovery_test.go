package bus

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestDiscoverySummarizesEachSessionWithoutRewritingIt(t *testing.T) {
	store := fixtureStore(t)
	for _, test := range []struct {
		kind     string
		listener bool
		idle     bool
	}{
		{"codex", false, true},
		{"claude", false, true},
		{"cursor", false, false},
		{"cursor", true, true},
	} {
		checkDiscoverySession(t, store, test.kind, test.listener, test.idle)
	}
}

func checkDiscoverySession(t *testing.T, store Store, kind string, listener, idle bool) {
	t.Helper()
	v, _ := register(t, store, kind)
	v.Name = "fixture teammate"
	v.State = model.StateApproval
	// Discovery uses seconds; the full session retains its original precision.
	v.UpdatedAt = "2026-10-01T12:34:56.123456789Z"
	if listener {
		v.Listener = &model.ListenerLease{ID: newID(), Generation: v.Generation}
	}
	if err := store.saveSession(v); err != nil {
		t.Fatal(err)
	}
	path, _ := store.sessionPath(v.ID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.Discover()
	if err != nil {
		t.Fatal(err)
	}
	var got *AgentInfo
	for i := range items {
		if items[i].ID == v.ID {
			got = &items[i]
		}
	}
	if got == nil || got.Name != v.Name || got.CWD != v.CWD || got.State != model.StateApproval || got.UpdatedAt != "2026-10-01T12:34:56Z" {
		t.Fatalf("discovery lost identity/activity: %+v", got)
	}
	checkIdleWake(t, *got, idle)
	checkDiscoverySummaryJSON(t, got, idle)
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatal("discovery changed the session record", err)
	}
	checkDiscoveryKeepsSessions(t, store, v.ID, v.UpdatedAt)
}

func checkDiscoveryKeepsSessions(t *testing.T, store Store, id, updatedAt string) {
	t.Helper()
	full, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range full {
		if session.ID == id && (session.Receive.Delivery == "" || session.Receive.Inbox == "" || session.UpdatedAt != updatedAt) {
			t.Fatal("full CLI/smoke session view lost its details")
		}
	}
}

func checkDiscoverySummaryJSON(t *testing.T, got *AgentInfo, idle bool) {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]json.RawMessage
	wantFields := 5
	if !idle {
		wantFields++
	}
	if err := json.Unmarshal(encoded, &row); err != nil || len(row) != wantFields {
		t.Fatalf("unexpected discovery fields: %s %v", encoded, err)
	}
	for _, omitted := range []string{"kind", "receive", "liveness", "delivery", "experimental", "approval_held"} {
		if row[omitted] != nil {
			t.Fatalf("discovery repeated default/detail %s: %s", omitted, encoded)
		}
	}
}

type discoveryAdapter struct {
	stubCodexAdapter
	idle bool
	busy model.DeliveryTiming
}

func (a discoveryAdapter) ReceiveCapabilities(model.Session) model.ReceiveCapabilities {
	c := a.stubCodexAdapter.ReceiveCapabilities(model.Session{})
	c.IdleWake, c.BusyDelivery = a.idle, a.busy
	return c
}

func TestDiscoveryDefaultsAndWakeOverrides(t *testing.T) {
	for _, timing := range []model.DeliveryTiming{model.DeliveryNextTurn, model.DeliveryBetweenTools, model.DeliveryNextHook, model.DeliveryNotification} {
		for _, idle := range []bool{false, true} {
			checkDiscoveryIdleWake(t, timing, idle)
		}
	}
}

func checkDiscoveryIdleWake(t *testing.T, timing model.DeliveryTiming, idle bool) {
	t.Helper()
	store := fixtureStore(t)
	registry, err := agent.NewRegistry(discoveryAdapter{idle: idle, busy: timing})
	if err != nil {
		t.Fatal(err)
	}
	store.registry = registry
	register(t, store, "codex")
	items, err := store.Discover()
	if err != nil || len(items) != 1 {
		t.Fatal("missing registered session", err)
	}
	row := items[0]
	if row.State != "" || row.Liveness != "" {
		t.Fatalf("discovery lost defaults: %+v", row)
	}
	checkIdleWake(t, row, idle)
	encoded, _ := json.Marshal(row)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"state", "liveness", "experimental", "delivery", "approval_held", "name"} {
		if fields[omitted] != nil {
			t.Fatalf("default %s must be omitted: %s", omitted, encoded)
		}
	}
}

func checkIdleWake(t *testing.T, row AgentInfo, idle bool) {
	t.Helper()
	if idle != (row.IdleWake == nil) || (row.IdleWake != nil && *row.IdleWake) {
		t.Fatalf("discovery lost idle capability: idle=%t row=%+v", idle, row)
	}
}

func TestDiscoveryEmptyList(t *testing.T) {
	items, err := fixtureStore(t).Discover()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(items)
	if err != nil || string(encoded) != "[]" {
		t.Fatalf("empty discovery must be an array: %s %v", encoded, err)
	}
}
