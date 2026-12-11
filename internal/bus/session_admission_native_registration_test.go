package bus

import (
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
)

func TestAdmissionNativeRegistrationKeepsEmptyProfileAndGrantsOnce(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("GROK_HOME", profile)
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	store := StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
	owner := thisProcess(t)
	native := newID()
	writeAdmissionNativeFixture(t, profile, native, &owner)
	chat, _, err := store.Register("grok", native, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	if chat.Owner == nil || chat.NativeConfigDir != "" {
		t.Fatal("registration changed core profile metadata or lost its verified owner")
	}
	files := admissionFilesFor(store)
	r, err := files.read(admissionSubjectOf(chat))
	if err != nil {
		t.Fatal(err)
	}
	if r.Subject.Profile != "" || !r.Available || r.Publication == nil {
		t.Fatal("fresh candidate has no canonical positive publication")
	}
	if err := checkAdmissionLocked(files, chat, admissionBuild(), currentAdmissionEvidence{true}); err != nil {
		t.Fatal(err)
	}
}
