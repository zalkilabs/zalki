package bus

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// Existing readers are unchanged on this d2ea95b9 base. This tests original
// strict Grok JSON beside the new namespace, not new-code enforcement in rc.13.
func TestAdmissionNamespaceLeavesOriginalGrokReaderCompatible(t *testing.T) {
	f := admissionTestFiles(t)
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	store := StoreAt(f.root, WithRegistry(registry))
	v := admissionTestSession()
	v.Owner = nil
	v.State = model.StateReady
	v.UpdatedAt = model.Timestamp()
	v.AdapterState = json.RawMessage(`{"identity":"issued"}`)
	v.PluginPolicy = json.RawMessage(`{"mode":"off"}`)
	key := "isolated-fixture-capability"
	v.KeyHash = admissionDigest([]byte(key))
	path, err := store.sessionPath(v.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	before, err := statefile.EncodeJSON(v, maxStateFileBytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := f.write(newHeldAdmission(admissionSubjectOf(v), nil, admissionTestBuild)); err != nil {
		t.Fatal(err)
	}
	if err := store.readLocked(func() error { _, err := store.authenticate(v.ID, key); return err }); err != nil {
		t.Fatal(err)
	}
	rows, skipped, err := store.DiscoverWithWarnings("", "")
	if err != nil || skipped != 0 || len(rows) != 1 {
		t.Fatalf("original reader compatibility: rows=%d skipped=%d err=%v", len(rows), skipped, err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("admission touched original strict session JSON")
	}
}
