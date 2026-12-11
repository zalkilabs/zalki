package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func correctionReadyPeers(t *testing.T) (admissionBed, model.Session, string) {
	t.Helper()
	b := newAdmissionBed(t)
	peer, key := b.addChat(t, &b.owner)
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(peer.ID, key); err != nil {
		t.Fatal(err)
	}
	return b, peer, key
}
func correctionOtherOwner(t *testing.T) model.ProcessRef {
	t.Helper()
	info, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	return model.ProcessRef{PID: info.PID, Start: info.Start, Role: "client"}
}
func correctionAdmissionBytes(t *testing.T, store Store) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(store.dir, "admission", "grok-v1", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string][]byte{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		all[path] = raw
	}
	return all
}
func correctionSetMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("permission fault needs a non-root test user")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, info.Mode().Perm()); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
	})
}

func TestCorrectionR1NativeContradictionIsDurableAndDoesNotReverse(t *testing.T) {
	b, peer, peerKey := correctionReadyPeers(t)
	other := correctionOtherOwner(t)
	path, _ := b.store.sessionPath(b.chat.ID)
	core, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &other)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	_, err = b.send(t, newID(), "known native owner contradiction")
	requireAdmissionRefusal(t, err)
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(core, after) {
		t.Fatal("native conflict rewrote the core owner comparison", err)
	}
	if err := b.service.ObserveActivity(peer.ID, peerKey); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
		_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: peer.ID, MessageID: newID(), Body: "peer already authenticated"})
		if err != nil {
			t.Fatal("unchanged contradiction reheld an authenticated peer", err)
		}
	}
}

func TestCorrectionR1ParsedDuplicateIsAnObservation(t *testing.T) {
	b := newAdmissionBed(t)
	raw, err := json.Marshal([]map[string]any{
		{"session_id": b.chat.NativeID, "pid": b.owner.PID, "pid_start": b.owner.Start},
		{"session_id": b.chat.NativeID, "pid": b.owner.PID, "pid_start": b.owner.Start},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("GROK_HOME"), "active_sessions.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	_, err = b.send(t, newID(), "parsed contradictory native rows")
	requireAdmissionRefusal(t, err)
}

func TestCorrectionR1ObservationFreeReadErrorWritesNothing(t *testing.T) {
	b := newAdmissionBed(t)
	before := correctionAdmissionBytes(t, b.store)
	path := filepath.Join(os.Getenv("GROK_HOME"), "active_sessions.json")
	correctionSetMode(t, path, 0)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
}

func TestCorrectionR1ArrivalReadErrorHoldsBeforeRefusal(t *testing.T) {
	b := newAdmissionBed(t)
	path := filepath.Join(os.Getenv("GROK_HOME"), "active_sessions.json")
	correctionSetMode(t, path, 0)
	_, _, err := b.store.Register("grok", newID(), "/fixture", nil)
	requireAdmissionRefusal(t, err)
	_, err = b.send(t, newID(), "arrival owner is unresolved")
	requireAdmissionRefusal(t, err)
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("failed arrival needed to return before A could recover", err)
	}
}

func TestCorrectionR3IncompleteDirectoryCannotClear(t *testing.T) {
	b := newAdmissionBed(t)
	before := correctionAdmissionBytes(t, b.store)
	correctionSetMode(t, filepath.Join(b.store.dir, "sessions"), 0100)
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
}
func TestCorrectionR3RecognizedNonGrokDamageDoesNotPoisonMembership(t *testing.T) {
	b := newAdmissionBed(t)
	path, _ := b.store.sessionPath(b.sender.ID)
	if err := os.WriteFile(path, []byte("damaged unrelated client"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("clearly non-Grok damage blocked Grok forever", err)
	}
	unknown := filepath.Join(b.store.dir, "sessions", "unclassified.json")
	if err := os.WriteFile(unknown, []byte("unclassified"), 0600); err != nil {
		t.Fatal(err)
	}
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
}

func correctionPluginRequest(t *testing.T, b admissionBed) PluginSendRequest {
	t.Helper()
	installation := newID()
	b.service.PluginInbox = func(JournalView, string, string, string, string) (func(model.Message, time.Time) error, error) {
		return func(model.Message, time.Time) error { return nil }, nil
	}
	parent, err := b.service.Send(t.Context(), SendRequest{Actor: b.chat.ID, Capability: b.key, To: "plugin:" + installation, MessageID: newID(), Body: "plugin question"})
	if err != nil {
		t.Fatal(err)
	}
	return PluginSendRequest{Installation: installation, Name: "fixture", ClientMessageID: "one-parent-reply", To: b.chat.ID, ReplyTo: parent.ID, Body: "reply"}
}
func TestCorrectionR4IntermittentTargetReadCannotSpendAllowance(t *testing.T) {
	b := newAdmissionBed(t)
	b.addChat(t, &b.owner)
	request := correctionPluginRequest(t, b)
	path, _ := b.store.sessionPath(b.chat.ID)
	if os.Getuid() == 0 {
		t.Skip("permission fault needs a non-root test user")
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	})
	debits := 0
	b.service.PluginSend = func(JournalView, string, string, string, string, string) (func() error, string, error) {
		if err := os.Chmod(path, 0); err != nil {
			return nil, "", err
		}
		return func() error { debits++; return os.Chmod(path, 0600) }, "revision", nil
	}
	_, err := b.service.SendFromPlugin(t.Context(), request)
	requireAdmissionRefusal(t, err)
	if debits != 0 {
		t.Fatal("failed first read bypassed admission and spent allowance", debits)
	}
}

func TestCorrectionR6RetiredAvailableGenerationFinalizesReplacement(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	before, err := files.read(admissionSubjectOf(b.chat))
	if err != nil || !before.Available {
		t.Fatal(err)
	}
	if err := b.store.locked(func() error {
		row, err := b.store.session(b.chat.ID)
		if err != nil {
			return err
		}
		retireSession(&row, "session_end")
		return b.store.saveSession(row)
	}); err != nil {
		t.Fatal(err)
	}
	other := correctionOtherOwner(t)
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), b.chat.NativeID, &other)
	replacement, _, err := b.store.Register("grok", b.chat.NativeID, "/fixture", nil)
	if err != nil {
		t.Fatal("normal replacement failed after its core publication", err)
	}
	if replacement.Generation == b.chat.Generation {
		t.Fatal("retired generation was reused")
	}
	old, err := files.read(admissionSubjectOf(b.chat))
	if err != nil {
		t.Fatal(err)
	}
	if !old.Missing || old.Available || old.Origin != "" || old.Credential != "" || old.Publication == nil || *old.Publication != *before.Publication {
		t.Fatal("old generation was not atomically held/missing with publication retained")
	}
}

func TestCorrectionR7OrdinaryCommitAddsNoCoverageWrite(t *testing.T) {
	b := newAdmissionBed(t)
	path := filepath.Join(b.store.dir, "admission", "grok-v1", "coverage.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.store.Update(b.sender.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("ordinary unrelated commit rewrote coverage", err)
	}
}

func TestCorrectionR8OrphanPreimageSurvivesCoverageGap(t *testing.T) {
	b, peer, _ := correctionReadyPeers(t)
	files := admissionFilesFor(b.store)
	admissionOrphanPointer(t, files, b.chat, "owner-attachment")
	if err := os.Remove(filepath.Join(b.store.dir, "admission", "grok-v1", "coverage.json")); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("gap reset destroyed the available terminal preimage", err)
	}
	if _, err := b.send(t, newID(), "single retry after exact use"); err != nil {
		t.Fatal(err)
	}
	_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: peer.ID, MessageID: newID(), Body: "other peer stays held"})
	requireAdmissionRefusal(t, err)
}
