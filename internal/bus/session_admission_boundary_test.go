package bus

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

type admissionBed struct {
	store     Store
	service   *Service
	chat      model.Session
	key       string
	sender    model.Session
	senderKey string
	owner     model.ProcessRef
}

func newAdmissionBed(t *testing.T) admissionBed {
	t.Helper()
	t.Setenv("GROK_HOME", t.TempDir())
	r, err := agent.NewRegistry(grok.New(), stubCodexAdapter{})
	if err != nil {
		t.Fatal(err)
	}
	store := StoreAt(filepath.Join(t.TempDir(), "state"), WithRegistry(r))
	sender, senderKey := register(t, store, "codex")
	b := admissionBed{store: store, service: &Service{Store: store}, sender: sender, senderKey: senderKey, owner: thisProcess(t)}
	b.chat, b.key = b.addChat(t, &b.owner)
	return b
}
func (b admissionBed) addChat(t *testing.T, owner *model.ProcessRef) (model.Session, string) {
	t.Helper()
	native := newID()
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), native, owner)
	v, key, err := b.store.Register("grok", native, "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	return v, key
}
func (b admissionBed) send(t *testing.T, id, body string) (model.Message, error) {
	t.Helper()
	return b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: b.chat.ID, MessageID: id, Body: body})
}
func requireAdmissionRefusal(t *testing.T, err error) {
	t.Helper()
	if !isAdmissionPreAcceptance(err) || model.ErrorCodeOf(err) != model.CodeUnavailable || err.Error() != admissionNeedsActivityText {
		t.Fatalf("wrong refusal: %v", err)
	}
}
func admissionBoundaryBytes(t *testing.T, store Store) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, pattern := range []string{"messages/*.json", "flood/*.json", "transactions/*.json"} {
		paths, err := filepath.Glob(filepath.Join(store.dir, pattern))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			out[path] = data
		}
	}
	return out
}
func requireAdmissionBytesUnchanged(t *testing.T, before, after map[string][]byte) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatal("refusal created a message/quota/intent")
	}
	for path, data := range before {
		if !bytes.Equal(data, after[path]) {
			t.Fatal("refusal changed an existing message/quota/intent", filepath.Base(path))
		}
	}
}

func TestAdmissionClearRefusesNewSendAndReplyBeforeAcceptance(t *testing.T) {
	b := newAdmissionBed(t)
	acceptedID := newID()
	old, err := b.send(t, acceptedID, "old accepted body")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := b.service.Send(t.Context(), SendRequest{Actor: b.chat.ID, Capability: b.key, To: b.sender.ID, MessageID: newID(), Body: "question"})
	if err != nil {
		t.Fatal(err)
	}
	newChat, newKey := b.addChat(t, &b.owner) // /clear registers a second native ID under the same process.
	before := admissionBoundaryBytes(t, b.store)
	id := newID()
	_, err = b.send(t, id, "refused new body")
	requireAdmissionRefusal(t, err)
	reply := ReplyRequest{Actor: b.sender.ID, Capability: b.senderKey, MessageID: parent.ID, Body: "answer"}
	_, err = b.service.Reply(t.Context(), reply)
	requireAdmissionRefusal(t, err)
	requireAdmissionBytesUnchanged(t, before, admissionBoundaryBytes(t, b.store))
	if _, err := b.store.message(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused send was accepted")
	}
	// Existing acceptance returns its original outcome despite the new hold.
	replayed, err := b.send(t, acceptedID, "old accepted body")
	if err != nil || replayed.ID != old.ID || replayed.Status != old.Status {
		t.Fatal("accepted-ID replay was replaced", err)
	}
	assertAdmissionNoInheritedBody(t, b, newChat, newKey, old)

	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("exact activity did not restore old chat", err)
	}
	if _, err := b.send(t, id, "refused new body"); err != nil {
		t.Fatal("identical refused send failed after activity", err)
	}
	answer, err := b.service.Reply(t.Context(), reply)
	if err != nil {
		t.Fatal(err)
	}
	again, err := b.service.Reply(t.Context(), reply)
	if err != nil || again.ID != answer.ID {
		t.Fatal("reply did not commit once", err)
	}
	got, err := b.store.message(parent.ID)
	if err != nil || got.AcknowledgedAt == "" {
		t.Fatal("successful reply did not ACK parent", err)
	}
}

func TestAdmissionExternalSendRequiresVisibleClearDurability(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	if err := applyAdmissionHoldLocked(files, admissionSubjectOf(b.chat), b.chat.Owner, newID(), admissionBuild()); err != nil {
		t.Fatal(err)
	}
	broken := files
	broken.replace = func(path string, data []byte) error {
		if err := fsutil.WriteAtomic(path, data); err != nil {
			return err
		}
		return os.ErrPermission
	}
	b.service.Store.admissionIO = &broken
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key))
	dir, err := files.directory(false)
	if err != nil {
		t.Fatal(err)
	}
	broken = files
	broken.syncDir = func(path string) error {
		if path == dir {
			return os.ErrPermission
		}
		return fsutil.SyncDir(path)
	}
	b.service.Store.admissionIO = &broken
	id := newID()
	before := admissionBoundaryBytes(t, b.store)
	_, err = b.send(t, id, "after uncertain clear")
	requireAdmissionRefusal(t, err)
	requireAdmissionBytesUnchanged(t, before, admissionBoundaryBytes(t, b.store))
	b.service.Store.admissionIO = nil
	if _, err := b.send(t, id, "after uncertain clear"); err != nil {
		t.Fatal("same send did not succeed after durability repair", err)
	}
}

func TestAdmissionExternalHealthyActivityWritesNothing(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	writes := 0
	files.observe = func(kind string) {
		if kind == "write" || kind == "pending-write" {
			writes++
		}
	}
	b.service.Store.admissionIO = &files
	for range 20 {
		if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
			t.Fatal(err)
		}
	}
	if writes != 0 {
		t.Fatalf("healthy external activity made %d durable admission writes", writes)
	}
}

func TestAdmissionPluginReplyRefusesBeforeAllowanceDebit(t *testing.T) {
	b := newAdmissionBed(t)
	b.addChat(t, &b.owner)
	calls := 0
	ledger := filepath.Join(t.TempDir(), "allowance")
	b.service.PluginSend = func(JournalView, string, string, string, string, string) (func() error, string, error) {
		return func() error { calls++; return os.WriteFile(ledger, []byte("debited"), 0600) }, "revision", nil
	}
	installation := newID()
	b.service.PluginInbox = func(JournalView, string, string, string, string) (func(model.Message, time.Time) error, error) {
		return func(model.Message, time.Time) error { return nil }, nil
	}
	b.service.Store.pluginDelivery = func(JournalView, string, model.Message) error { return nil }
	parent, err := b.service.Send(t.Context(), SendRequest{Actor: b.chat.ID, Capability: b.key, To: "plugin:" + installation, MessageID: newID(), Body: "plugin question"})
	if err != nil {
		t.Fatal(err)
	}
	request := PluginSendRequest{Installation: installation, Name: "fixture", ClientMessageID: "same-retry", To: b.chat.ID, ReplyTo: parent.ID, Body: "plugin answer"}
	_, err = b.service.SendFromPlugin(t.Context(), request)
	requireAdmissionRefusal(t, err)
	if calls != 0 {
		t.Fatal("held target spent plugin allowance")
	}
	if _, err := os.Stat(ledger); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("held target wrote allowance ledger")
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	first, err := b.service.SendFromPlugin(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := b.service.SendFromPlugin(t.Context(), request)
	if err != nil || first.ID != second.ID || calls != 1 {
		t.Fatal("plugin retry debited or committed more than once", err)
	}
}

func TestAdmissionClearPreservesAnOpenOtherProcessChat(t *testing.T) {
	b := newAdmissionBed(t)
	info, err := procwatch.Read(os.Getppid())
	if err != nil {
		t.Fatal(err)
	}
	other := model.ProcessRef{PID: info.PID, Start: info.Start, Role: "client"}
	open, _ := b.addChat(t, &other)
	b.addChat(t, &b.owner)
	if _, err := b.send(t, newID(), "old same-process ID"); !isAdmissionPreAcceptance(err) {
		t.Fatal(err)
	}
	sent, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: open.ID, MessageID: newID(), Body: "open peer still receives"})
	if err != nil || sent.To != open.ID || !sent.WaitsForHook() {
		t.Fatal("independent open chat lost delivery", sent.Status, err)
	}
}

func TestAdmissionKnownPartialRestoreInvalidatesAllExemptionsBeforeUse(t *testing.T) {
	b := newAdmissionBed(t)
	other, otherKey := b.addChat(t, &b.owner)
	for _, auth := range []struct{ actor, key string }{{b.chat.ID, b.key}, {other.ID, otherKey}} {
		if err := b.service.ObserveActivity(auth.actor, auth.key); err != nil {
			t.Fatal(err)
		}
	}
	// Internal recovery contract: discard the coverage witness before loading a
	// known partial restore. Consistent whole-root snapshots need no such repair.
	if err := os.Remove(filepath.Join(b.store.dir, "admission", "grok-v1", "coverage.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.send(t, newID(), "cannot trust restored exemption"); !isAdmissionPreAcceptance(err) {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	if _, err := b.send(t, newID(), "one exact authenticated retry"); err != nil {
		t.Fatal(err)
	}
	_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: other.ID, MessageID: newID(), Body: "other did not authenticate"})
	requireAdmissionRefusal(t, err)
}

func assertAdmissionNoInheritedBody(t *testing.T, b admissionBed, newChat model.Session, newKey string, old model.Message) {
	t.Helper()
	batch, err := inboxReads(b.store).readMessages(MessageQuery{Actor: newChat.ID, Capability: newKey, History: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range batch.Messages {
		if msg.ID == old.ID || msg.Body == "old accepted body" {
			t.Fatal("old body inherited by the new ID")
		}
	}
}
