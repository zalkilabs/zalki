package bus

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func writeAdmissionNativeOwner(profile, native string, owner *model.ProcessRef) error {
	if profile == "" {
		profile = os.Getenv("GROK_HOME")
	}
	var rows []map[string]any
	path := filepath.Join(profile, "active_sessions.json")
	if prior, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(prior, &rows); err != nil {
			return err
		}
	}
	kept := []map[string]any{}
	for _, row := range rows {
		if row["session_id"] != native {
			kept = append(kept, row)
		}
	}
	if owner != nil {
		kept = append(kept, map[string]any{"session_id": native, "pid": owner.PID, "pid_start": owner.Start})
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0600)
}

func writeAdmissionNativeFixture(t *testing.T, profile, native string, owner *model.ProcessRef) {
	t.Helper()
	if err := writeAdmissionNativeOwner(profile, native, owner); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionOwnerlessPeerRemainsInPriorOwnerScope(t *testing.T) {
	owner := thisProcess(t)
	other, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	independent := &model.ProcessRef{PID: other.PID, Start: other.Start, Role: "client"}
	a, b, c := admissionTestSession(), admissionTestSession(), admissionTestSession()
	b.Owner = &owner
	c.Owner = independent
	old := newHeldAdmission(admissionSubjectOf(a), nil, admissionBuild())
	old.Operation = &admissionOperation{Token: newID(), Kind: "owner-attachment", Phase: "protecting", Proposal: admissionProposal(a), PriorOwner: &owner, NextOwner: independent, Peers: []admissionSubject{}}
	peer := newHeldAdmission(admissionSubjectOf(c), independent, admissionBuild())
	v := admissionSnapshot{records: []admissionRecord{old, peer}}
	peers, _ := registrationAdmissionPeers(v, b, model.Session{}, false)
	if !admissionContains(peers, admissionSubjectOf(a)) {
		t.Fatal("ownerless A from B's prior process was omitted")
	}
	if admissionContains(peers, admissionSubjectOf(c)) {
		t.Fatal("proved distinct owner unnecessarily grouped with B")
	}
}

func TestAdmissionVisibleClearNeedsDurabilityBeforeAvailability(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	r := admissionWriteHeld(t, f, a)
	broken := f
	broken.replace = func(path string, data []byte) error {
		if err := fsutil.WriteAtomic(path, data); err != nil {
			return err
		}
		return os.ErrPermission // Rename visible, caller cannot trust its sync result.
	}
	if err := clearAdmissionLocked(broken, captureAdmissionActivity(a, r.Barrier), a, admissionTestCursor(1), admissionTestBuild); !isAdmissionPreAcceptance(err) {
		t.Fatal(err)
	}
	dir, err := f.directory(false)
	if err != nil {
		t.Fatal(err)
	}
	broken = f
	broken.syncDir = func(path string) error {
		if path == dir {
			return os.ErrPermission
		}
		return fsutil.SyncDir(path)
	}
	if err := checkAdmissionLocked(broken, a, admissionTestBuild, currentAdmissionEvidence{true}); !isAdmissionPreAcceptance(err) {
		t.Fatal("visible unsynced clear was accepted", err)
	}
	if err := checkAdmissionLocked(f, a, admissionTestBuild, currentAdmissionEvidence{true}); err != nil {
		t.Fatal("repaired clear did not become available", err)
	}
}

func TestAdmissionRefusedRegistrationDoesNotSettleOldApproval(t *testing.T) {
	profile := t.TempDir()
	t.Setenv("GROK_HOME", profile)
	registry, err := agent.NewRegistry(grok.New(), stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	store := StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(registry))
	owner := thisProcess(t)
	native := newID()
	writeAdmissionNativeFixture(t, profile, native, &owner)
	target, _, err := store.Register("grok", native, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(target.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	sender, key := register(t, store, "codex")
	service := Service{Store: store}
	msg, err := service.Send(t.Context(), SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: newID(), Body: "accepted old approval"})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.dir, "messages", msg.ID+".json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	core, err := store.sessionPath(target.ID)
	if err != nil {
		t.Fatal(err)
	}
	coreBefore, err := os.ReadFile(core)
	if err != nil {
		t.Fatal(err)
	}
	writeAdmissionNativeFixture(t, profile, native, nil)
	if _, _, err := store.Register("grok", native, "/workspace", nil); !isAdmissionPreAcceptance(err) {
		t.Fatal("missing owner did not refuse preflight", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("refused setup settled or changed accepted message", err)
	}
	coreAfter, err := os.ReadFile(core)
	if err != nil || !bytes.Equal(coreBefore, coreAfter) {
		t.Fatal("refused setup changed old registration", err)
	}
}
