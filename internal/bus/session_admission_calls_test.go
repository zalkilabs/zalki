package bus

import (
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestAdmissionAttestedWitnessIsSealedAndReleased(t *testing.T) {
	g := newCallGrants()
	a := admissionTestSession()
	w := captureAdmissionActivity(a, newID())
	proof, release := g.addAttested(callRecord{Actor: a.ID, Generation: a.Generation}, w)
	defer release()
	w.owner.PID++
	got, ok := g.attestedWitness(proof)
	if !ok || got.owner.PID != a.Owner.PID {
		t.Fatal("constructor retained mutable owner input")
	}
	got.owner.PID++
	again, ok := g.attestedWitness(proof)
	if !ok || again.owner.PID != a.Owner.PID {
		t.Fatal("lookup exposed mutable sealed state")
	}
	release()
	if _, ok := g.attestedWitness(proof); ok || g.holds(proof, a) {
		t.Fatal("released call retained proof or witness")
	}
}

func TestAdmissionListenerStyleGrantNeverAcquiresActivity(t *testing.T) {
	g := newCallGrants()
	a := admissionTestSession()
	proof, release := g.add(callRecord{Actor: a.ID, Generation: a.Generation})
	defer release()
	if !g.holds(proof, a) {
		t.Fatal("witnessless proof lost its original authentication behavior")
	}
	if _, ok := g.attestedWitness(proof); ok {
		t.Fatal("listener-style grant gained call activity")
	}
}

func TestAdmissionActualAttestationCapturesIssueTimeIdentity(t *testing.T) {
	store := callStore(t)
	a := codexSession(t, store)
	if err := calls(store).record(a.ID, "sealed-call", false); err != nil {
		t.Fatal(err)
	}
	grant, attested, err := calls(store).attest(codexMeta("sealed-call", a))
	if err != nil || !attested {
		t.Fatal(err)
	}
	defer grant.Release()
	w, ok := calls(store).attestedWitness(grant.Proof)
	if !ok || w.subject != admissionSubjectOf(a) || w.credential != admissionCredential(a) {
		t.Fatal("attested call lacks the immutable issuance snapshot")
	}
	// Same-generation mutation after issuance cannot turn the proof into a
	// new credential/profile/owner observation at callback time.
	changed := a
	changed.KeyHash = admissionDigest([]byte("rotated"))
	changed.NativeConfigDir = "/different-profile"
	changed.Owner = &model.ProcessRef{PID: 2345, Start: "new-owner", Role: "client"}
	if err := store.locked(func() error { return store.saveSession(changed) }); err != nil {
		t.Fatal(err)
	}
	again, ok := calls(store).attestedWitness(grant.Proof)
	if !ok || again.subject != w.subject || again.credential != w.credential || !equalAdmissionOwner(again.owner, w.owner) {
		t.Fatal("old proof was refreshed from new registration fields")
	}
	if matchesAdmissionPreimage(again, changed, admissionRecord{Subject: admissionSubjectOf(changed)}) {
		t.Fatal("changed exact identity matched issuance witness")
	}
}

func TestAdmissionDirectAttestationHasWitnessWithoutAdmissionIO(t *testing.T) {
	store := directStore(t)
	a := directSession(t, store)
	grant, attested, err := calls(store).attest(map[string]any{"client/chat_id": nativeOf(a)})
	if err != nil || !attested {
		t.Fatal(err)
	}
	defer grant.Release()
	w, ok := calls(store).attestedWitness(grant.Proof)
	if !ok || w.subject != admissionSubjectOf(a) || w.barrier != "" {
		t.Fatal("direct attestation has wrong issuance snapshot")
	}
	// The non-Grok path has no admission namespace to read or create.
	files := admissionFilesFor(store)
	if _, err := files.directory(false); err == nil {
		t.Fatal("non-Grok issuance created admission state")
	}
}

func TestAdmissionRepeatedAvailableActivityMakesNoDurableWrites(t *testing.T) {
	f := admissionTestFiles(t)
	a := admissionTestSession()
	admissionWriteHeld(t, f, a)
	writes := 0
	f.observe = func(kind string) {
		if kind == "write" || kind == "pending-write" {
			writes++
		}
	}
	admissionActivate(t, f, a, admissionTestCursor(1))
	if writes != 1 {
		t.Fatalf("initial hold restoration writes=%d want=1", writes)
	}
	writes = 0
	for range 20 {
		admissionActivate(t, f, a, admissionTestCursor(2))
	}
	if writes != 0 {
		t.Fatalf("already-available repeated activity caused %d durable writes", writes)
	}
	admissionAvailable(t, f, a, true)
	if err := applyAdmissionHoldLocked(f, admissionSubjectOf(a), a.Owner, newID(), admissionTestBuild); err != nil {
		t.Fatal(err)
	}
	writes = 0
	admissionActivate(t, f, a, admissionTestCursor(3))
	if writes != 1 {
		t.Fatal("new hold did not receive its own durable clear")
	}
}
