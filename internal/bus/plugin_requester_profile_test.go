package bus

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func requesterProfileFixture(t *testing.T) (Store, model.Session) {
	t.Helper()
	root := t.TempDir()
	store := profileFixtureStore(t, &root, nil)
	row, _ := register(t, store, "fourth")
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	row.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
	path, _ := store.sessionPath(row.ID)
	if err := writeJSON(path, row); err != nil {
		t.Fatal(err)
	}
	return store, row
}

func TestRequesterProfileRequiresCurrentExactRow(t *testing.T) {
	for _, kind := range []string{"ok", "generation", "retired", "exited", "profile", "owner", "policy", "policy-and-generation", "plugin-address", "missing"} {
		t.Run(kind, func(t *testing.T) {
			checkRequesterProfileRow(t, kind)
		})
	}
}

func checkRequesterProfileRow(t *testing.T, kind string) {
	t.Helper()
	store, row := requesterProfileFixture(t)
	id, gen := row.ID, row.Generation
	id, gen = alterRequesterProfileRow(t, &row, kind, id, gen)
	path, _ := store.sessionPath(row.ID)
	if err := writeJSON(path, row); err != nil {
		t.Fatal(err)
	}
	before := readCommitFile(t, path)
	if err := WithJournalRead(store, func(v JournalView) error {
		got, err := v.RequesterProfile(id, gen, "external")
		checkRequesterProfileProjection(t, v, row, id, gen, kind, got, err)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, readCommitFile(t, path)) {
		t.Fatal("PROFILE_READ_WROTE_NATIVE")
	}
}

func TestRequesterProfileViewEndsWithJournalScope(t *testing.T) {
	store, row := requesterProfileFixture(t)
	var retained JournalView
	if err := WithJournalRead(store, func(v JournalView) error {
		retained = v
		_, err := v.RequesterProfile(row.ID, row.Generation, "external")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []JournalView{{}, retained} {
		got, err := v.RequesterProfile(row.ID, row.Generation, "external")
		if !errors.Is(err, errJournalViewInactive) || !reflect.DeepEqual(got, PluginRequesterProfile{}) {
			t.Fatal("EXPIRED_PROFILE_VIEW", got, err)
		}
	}
	rows, err := store.List()
	if err != nil || len(rows) != 1 || rows[0].NativeConfigDir != "" {
		t.Fatal("DISCOVERY_PROFILE_LEAK", rows, err)
	}
}

func alterRequesterProfileRow(t *testing.T, row *model.Session, kind, id, gen string) (string, string) {
	t.Helper()
	switch kind {
	case "generation":
		gen = newID()
	case "retired":
		row.Retired = true
	case "exited":
		row.Owner.Start = "not-this-process"
	case "profile":
		row.NativeConfigDir = ""
	case "owner":
		row.Owner = nil
	case "policy", "policy-and-generation":
		policy, ok := decodeSessionPluginPolicy(*row)
		if !ok {
			t.Fatal("policy fixture")
		}
		policy.Mode = "off"
		row.PluginPolicy, _ = encodeSessionPluginPolicy(policy)
		if kind == "policy-and-generation" {
			gen = newID()
		}
	case "plugin-address":
		id = "plugin:" + newID()
	case "missing":
		id = "fourth:" + newID()
	}
	return id, gen
}

func checkRequesterProfileProjection(t *testing.T, v JournalView, row model.Session, id, gen, kind string, got PluginRequesterProfile, err error) {
	t.Helper()
	if kind != "ok" {
		if err == nil || !reflect.DeepEqual(got, PluginRequesterProfile{}) {
			t.Fatal("REFUSED_PROFILE_RELEASED", got, err)
		}
		if kind == "policy-and-generation" && model.ErrorCodeOf(err) == model.CodeConflict {
			t.Fatal("WITHDRAWN_MEMBERSHIP_EXPOSED_ROTATION")
		}
		return
	}
	checkExactRequesterProfile(t, got, row, err)
	got.Owner.Start = "detached"
	again, err := v.RequesterProfile(id, gen, "external")
	if err != nil || again.Owner.Start != row.Owner.Start {
		t.Fatal("SHARED_OWNER_PROJECTION", err)
	}
	checkRequesterProfileFields(t, again)
}

func checkRequesterProfileFields(t *testing.T, again PluginRequesterProfile) {
	t.Helper()
	raw, _ := json.Marshal(again)
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 6 || fields["key_hash"] != nil || fields["native_id"] != nil {
		t.Fatal("PROFILE_WHITELIST", string(raw))
	}
	for _, key := range []string{"id", "generation", "cwd", "native_config_dir", "owner", "liveness"} {
		if _, ok := fields[key]; !ok {
			t.Fatal("PROFILE_EXPECTED_FIELD_MISSING", key)
		}
	}
	ownerFields, ok := fields["owner"].(map[string]any)
	if !ok || len(ownerFields) != 3 || ownerFields["pid"] == nil || ownerFields["start"] == nil || ownerFields["role"] == nil {
		t.Fatal("OWNER_WHITELIST", string(raw))
	}
}

func checkExactRequesterProfile(t *testing.T, got PluginRequesterProfile, row model.Session, err error) {
	t.Helper()
	if err != nil || got.ID != row.ID || got.Generation != row.Generation || got.CWD != row.CWD || got.NativeConfigDir != row.NativeConfigDir || got.Owner == nil || *got.Owner != *row.Owner || got.Liveness != model.LivenessAlive {
		t.Fatal("EXACT_PROFILE_MISSING", got, err)
	}
}
