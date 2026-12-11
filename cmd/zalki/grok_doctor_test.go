package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// The doctor gives an adapter the states of its live chats, so that the adapter can say which chats
// had a claim refused. The registry here holds the adapter by hand: it is not offered to users yet.
func TestDoctorShowsAChatWhoseIdentityWasClaimedMoreThanOnce(t *testing.T) {
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	home := configTestHome(t)
	t.Setenv("PATH", t.TempDir())
	store, err := bus.NewStore(filepath.Join(home, "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".grok")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GROK_HOME", dir)
	quietID, refusedID := model.NewUUID(), model.NewUUID()
	writeGrokFixtureRow(t, dir, quietID, os.Getpid())
	writeGrokFixtureRow(t, dir, refusedID, os.Getpid())
	quiet, _, err := store.Register("grok", quietID, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	refused, _, err := store.Register("grok", refusedID, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(refused.ID, ":", "_")+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["adapter_state"] = json.RawMessage(`{"identity":"issued","refused":2}`)
	if raw, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	opts := stubOpts(t)
	opts.registry, opts.home = registry, home
	checks := adapterSections(opts, report, map[string]any{}, nil, "")
	found := make([]string, 0, len(checks))
	for _, check := range checks {
		found = append(found, check.Name)
	}
	joined := strings.Join(found, "\n")
	if !strings.Contains(joined, "Grok Build: 1 chat had its identity claimed more than once") {
		t.Fatalf("the doctor did not name the chat (%s is quiet): %q", quiet.ID, joined)
	}
}
