package bus

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

type correctionOwnerScript struct {
	grok.Adapter
	read func(string) (*model.ProcessRef, error)
}

func (a correctionOwnerScript) SessionOwner(_ string, native string) (*model.ProcessRef, error) {
	return a.read(native)
}
func correctionScriptOwner(t *testing.T, b *admissionBed, read func(string) (*model.ProcessRef, error)) {
	t.Helper()
	r, err := agent.NewRegistry(correctionOwnerScript{Adapter: grok.New(), read: read}, stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	b.store.registry = r
	b.service.Store = b.store
}
func correctionAssertHeld(t *testing.T, b admissionBed, target model.Session) {
	t.Helper()
	_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: target.ID, MessageID: newID(), Body: "after observed owner contradiction"})
	requireAdmissionRefusal(t, err)
}

func TestCorrectionOwnerActivityGuardBeforeMembershipScan(t *testing.T) {
	b := newAdmissionBed(t)
	other := correctionOtherOwner(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &other)
	path := filepath.Join(b.store.dir, "sessions")
	correctionSetMode(t, path, 0100)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, b.chat)
}
func TestCorrectionOwnerActivityGuardBeforeCoverageScan(t *testing.T) {
	b := newAdmissionBed(t)
	other := correctionOtherOwner(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &other)
	// Keep the head readable, but fail an older event in the retained coverage
	// suffix. The contradiction must survive that later fallible scan too.
	if err := b.store.Update(b.sender.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	meta, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(b.store.dir, eventRecordPath(meta.Last-1))
	correctionSetMode(t, path, 0)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, b.chat)
}
func TestCorrectionOwnerArrivalGuardBeforeMembershipScan(t *testing.T) {
	b := newAdmissionBed(t)
	path := filepath.Join(b.store.dir, "sessions")
	correctionSetMode(t, path, 0100)
	next := admissionTestSession()
	next.Owner = nil
	// Call the locked seam directly: the core constructor has no reason to read
	// the complete membership before the authenticated arrival reaches it.
	err := b.store.locked(func() error {
		_, err := prepareRegistrationAdmission(b.store, &next, model.Session{}, false)
		return err
	})
	requireAdmissionRefusal(t, err)
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, b.chat)
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("failed arrival never returned", err)
	}
}
func TestCorrectionOwnerCompletionProtectsSecondObservedGroup(t *testing.T) {
	b := newAdmissionBed(t)
	other := correctionOtherOwner(t)
	peer, peerKey := b.addChat(t, &other)
	if err := b.service.ObserveActivity(peer.ID, peerKey); err != nil {
		t.Fatal(err)
	}
	native := newID()
	calls := 0
	correctionScriptOwner(t, &b, func(id string) (*model.ProcessRef, error) {
		if id != native {
			return grok.New().SessionOwner("", id)
		}
		calls++
		if calls == 1 {
			return &b.owner, nil
		}
		return &other, nil
	})
	if _, _, err := b.store.Register("grok", native, "/fixture", nil); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("expected preparation and completion reads", calls)
	}
	correctionAssertHeld(t, b, peer)
	correctionAssertHeld(t, b, b.chat)
}
func TestCorrectionOwnerHookParsedContradictionSurvivesScanFailure(t *testing.T) {
	b := newAdmissionBed(t)
	correctionScriptOwner(t, &b, func(string) (*model.ProcessRef, error) { return nil, correctionParsedOwnerError{} })
	path := filepath.Join(b.store.dir, "sessions")
	correctionSetMode(t, path, 0100)
	_ = b.store.rememberOwner(b.chat.ID, "grok", true)
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, b.chat)
}

type correctionParsedOwnerError struct{}

func (correctionParsedOwnerError) Error() string               { return "parsed duplicate rows" }
func (correctionParsedOwnerError) ObservedOwnerConflict() bool { return true }

func TestCorrectionOwnerHookFirstChangeSurvivesSecondReadError(t *testing.T) {
	b := newAdmissionBed(t)
	other := correctionOtherOwner(t)
	peer, _ := b.addChat(t, &other)
	calls := 0
	correctionScriptOwner(t, &b, func(string) (*model.ProcessRef, error) {
		calls++
		if calls == 1 {
			return &other, nil
		}
		return nil, os.ErrPermission
	})
	requireAdmissionRefusal(t, b.store.rememberOwner(b.chat.ID, "grok", true))
	correctionAssertHeld(t, b, peer)
}
func TestCorrectionOwnerHookLateRowNeverHoldsOrClears(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "healthy", true: "held"}[held], func(t *testing.T) {
			b := newAdmissionBed(t)
			if held {
				b.addChat(t, &b.owner)
			}
			writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, nil)
			before := correctionAdmissionBytes(t, b.store)
			if err := b.store.rememberOwner(b.chat.ID, "grok", true); err != nil {
				t.Fatal(err)
			}
			requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
			r, err := admissionFilesFor(b.store).read(admissionSubjectOf(b.chat))
			if err != nil || r.Available == held {
				t.Fatal("hook changed admission on late row", err)
			}
		})
	}
}
func TestCorrectionOwnerObservedConflictPreservesOrphanPreimage(t *testing.T) {
	b, peer, _ := correctionReadyPeers(t)
	files := admissionFilesFor(b.store)
	admissionOrphanPointer(t, files, b.chat, "owner-attachment")
	path := filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename())
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := correctionOtherOwner(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &other)
	dir := filepath.Join(b.store.dir, "sessions")
	correctionSetMode(t, dir, 0100)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("overwrote orphan preimage", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, peer)
}
func TestCorrectionOwnerHookObservationFreeErrorWritesNothing(t *testing.T) {
	b := newAdmissionBed(t)
	before := correctionAdmissionBytes(t, b.store)
	correctionScriptOwner(t, &b, func(string) (*model.ProcessRef, error) { return nil, os.ErrPermission })
	err := b.store.rememberOwner(b.chat.ID, "grok", true)
	if err != nil && !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
}

func TestCorrectionOwnerHookFirstChangeSurvivesSecondDifferentOwner(t *testing.T) {
	b := newAdmissionBed(t)
	other := correctionOtherOwner(t)
	peer, peerKey := b.addChat(t, &other)
	calls := 0
	correctionScriptOwner(t, &b, func(native string) (*model.ProcessRef, error) {
		if native != b.chat.NativeID {
			return grok.New().SessionOwner("", native)
		}
		calls++
		if calls == 1 {
			return &other, nil
		}
		return &b.owner, nil
	})
	if err := b.store.rememberOwner(b.chat.ID, "grok", true); err != nil {
		t.Fatal(err)
	}
	correctionAssertHeld(t, b, peer)
	if err := b.service.ObserveActivity(peer.ID, peerKey); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := b.store.rememberOwner(b.chat.ID, "grok", true); err != nil {
			t.Fatal(err)
		}
	}
	_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: peer.ID, MessageID: newID(), Body: "first conflict already protected"})
	if err != nil {
		t.Fatal("normal hook reheld a used peer", err)
	}
}
