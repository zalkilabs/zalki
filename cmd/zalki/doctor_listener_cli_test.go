package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestDoctorCLIShowsTheHintForEachListenerGroup(t *testing.T) {
	binary := checkRealBinary(t)
	home := t.TempDir()
	store, err := bus.NewStore(filepath.Join(home, "state"), adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	unarmed, _, err := store.Register("cursor", "00000000-0000-4000-8000-000000000121", home, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy, key, err := store.Register("cursor", "00000000-0000-4000-8000-000000000122", home, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A lifetime lock without a recorded lease looks like an earlier listener.
	lease, err := store.AcquireListenerLease(legacy.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close(nil) })

	args := []string{"doctor", "--state", store.Dir(), "--log-level", "off"}
	output, stderr, code := runInstalledBinary(t, binary, home, args...)
	if code != 0 {
		t.Fatalf("doctor exited %d: %s\n%s", code, stderr, output)
	}
	raw, stderr, code := runInstalledBinary(t, binary, home, append(args, "--json")...)
	if code != 0 {
		t.Fatalf("doctor --json exited %d: %s\n%s", code, stderr, raw)
	}
	var report struct {
		Checks   []doctorCheck             `json:"checks"`
		Sessions []model.SessionDiagnostic `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", err, raw)
	}
	for _, want := range []struct{ id, health, hintPrefix string }{
		{unarmed.ID, "not_armed", "In this Cursor session, arm one native Shell cursor-listen task"},
		{legacy.ID, "legacy_running", "Cancel this conversation's running cursor-listen task"},
	} {
		i := slices.IndexFunc(report.Sessions, func(s model.SessionDiagnostic) bool { return s.ID == want.id })
		if i < 0 || report.Sessions[i].ListenerHealth != want.health || !strings.HasPrefix(report.Sessions[i].RecoveryHint, want.hintPrefix) {
			t.Fatalf("doctor did not diagnose %s as %s: %+v", want.id, want.health, report.Sessions)
		}
		name := "Cursor (" + want.id + "): 1 session has no running listener, so an idle chat is not woken"
		fix := report.Sessions[i].RecoveryHint
		if !slices.Contains(report.Checks, doctorCheck{Name: name, Status: checkNote, Fix: fix}) {
			t.Fatalf("doctor JSON lost the session-specific listener hint for %s: %+v", want.id, report.Checks)
		}
		if !strings.Contains(output, name+"\n          Next: "+fix+"\n") {
			t.Fatalf("doctor text lost the session-specific listener hint for %s:\n%s", want.id, output)
		}
	}
}
