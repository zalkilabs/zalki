package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestAdmissionRegistrationCrashRecoveryDoesNotWaitForReturningB(t *testing.T) {
	// First bind the actual operation's write count, including pointer and receipt.
	count := runAdmissionRegistrationCut(t, 0, false)
	for _, after := range []bool{false, true} {
		for n := 1; n <= count; n++ {
			t.Run(strconv.FormatBool(after)+"/"+strconv.Itoa(n), func(t *testing.T) { runAdmissionRegistrationCut(t, n, after) })
		}
	}
}
func runAdmissionRegistrationCut(t *testing.T, failAt int, after bool) int {
	t.Helper()
	b := newAdmissionBed(t)
	peer, peerKey := b.addChat(t, &b.owner)
	for _, auth := range []struct{ actor, key string }{{b.chat.ID, b.key}, {peer.ID, peerKey}} {
		if err := b.service.ObserveActivity(auth.actor, auth.key); err != nil {
			t.Fatal(err)
		}
	}
	native := newID()
	writeAdmissionNativeFixture(t, os.Getenv("GROK_HOME"), native, &b.owner)
	files := admissionFilesFor(b.store)
	writes := 0
	files.replace = func(path string, data []byte) error {
		writes++
		if writes == failAt && !after {
			return os.ErrPermission
		}
		if err := fsutil.WriteAtomic(path, data); err != nil {
			return err
		}
		if writes == failAt {
			return os.ErrPermission
		}
		return nil
	}
	b.store.admissionIO = &files
	_, _, err := b.store.Register("grok", native, "/fixture", nil)
	if failAt == 0 && err != nil {
		t.Fatal(err)
	}
	if failAt != 0 && !errors.Is(err, os.ErrPermission) {
		t.Fatal("write cut not observed", failAt, writes, err)
	}
	// A fresh Store has no private IO seam or positive in-memory evidence. B never
	// returns. A's one external authenticated use must finish any guard and clear A.
	fresh := StoreAt(b.store.dir, WithRegistry(b.store.registry))
	service := &Service{Store: fresh}
	if err := service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("A needed a second use or B's return", err)
	}
	if _, err := service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: b.chat.ID, MessageID: newID(), Body: "one retry after use"}); err != nil {
		t.Fatal(err)
	}
	assertAdmissionRegistrationRecovered(t, service, b, peer, native, failAt == 0)

	return writes
}

func TestAdmissionUnrelatedRetainedTrafficDoesNotReholdHealthyIdleChat(t *testing.T) {
	const total = 4100
	b := newAdmissionBed(t)
	before, err := os.ReadFile(filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename()))
	if err != nil {
		t.Fatal(err)
	}
	start, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	// The first events fill the retained window with prepared records written
	// without disk flushes. Every event after those goes through the production journal,
	// so each eviction of the chat's own history runs through production retention.
	fill := int(maxRetainedEvents - start.Count)
	for range fill {
		appendCorrectionEvent(t, b.store, false)
	}
	for n := fill; n < total; n++ {
		state := model.StateBusy
		if n%2 == 1 {
			state = model.StateReady
		}
		if err := b.store.Update(b.sender.ID, state, false); err != nil {
			t.Fatal(n, err)
		}
	}
	end, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	if end.Last != start.Last+total || end.Count != maxRetainedEvents || end.First <= start.Last {
		t.Fatalf("the events the chat started with were not all evicted: start %+v, end %+v", start, end)
	}
	fresh := StoreAt(b.store.dir, WithRegistry(b.store.registry))
	service := &Service{Store: fresh}
	if _, err := service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: b.chat.ID, MessageID: newID(), Body: "idle but healthy after unrelated traffic"}); err != nil {
		t.Fatal("unrelated event retention reheld idle chat", err)
	}
	after, err := os.ReadFile(filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename()))
	if err != nil || string(before) != string(after) {
		t.Fatal("unrelated traffic rewrote idle admission", err)
	}
}

func TestAdmissionConsistentWholeRootSnapshotPreservesHoldAndAvailability(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(strconv.FormatBool(held), func(t *testing.T) {
			b := newAdmissionBed(t)
			if held {
				b.addChat(t, &b.owner)
			}
			restored := filepath.Join(t.TempDir(), "restored-state")
			copyAdmissionSnapshot(t, b.store, restored)
			service := &Service{Store: StoreAt(restored, WithRegistry(b.store.registry))}
			request := SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: b.chat.ID, MessageID: newID(), Body: "consistent whole-root snapshot"}
			_, err := service.Send(t.Context(), request)
			if held {
				requireAdmissionRefusal(t, err)
			} else if err != nil {
				t.Fatal("consistent snapshot lost healthy exemption", err)
			}
		})
	}
}

func copyAdmissionSnapshot(t *testing.T, store Store, restored string) {
	t.Helper()
	if err := store.locked(func() error {
		return filepath.WalkDir(store.dir, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(store.dir, path)
			if err != nil {
				return err
			}
			target := filepath.Join(restored, rel)
			if entry.IsDir() {
				return os.MkdirAll(target, 0700)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, 0600)
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func assertAdmissionRegistrationRecovered(t *testing.T, service *Service, b admissionBed, peer model.Session, native string, observed bool) {
	t.Helper()
	records, err := admissionFilesFor(service.Store).records()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Subject.Native == native {
			observed = true
			if admissionOperationActive(r.Operation) {
				t.Fatal("B left an active guard after A authenticated")
			}
		}
	}
	if observed {
		if _, err := service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: peer.ID, MessageID: newID(), Body: "peer has not authenticated"}); !isAdmissionPreAcceptance(err) {
			t.Fatal("A restored a different peer", err)
		}
	}
}

func TestAdmissionUnverifiedArrivalEndsBeforeExactExternalRecovery(t *testing.T) {
	b := newAdmissionBed(t)
	peer, peerKey := b.addChat(t, &b.owner)
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	if err := b.service.ObserveActivity(peer.ID, peerKey); err != nil {
		t.Fatal(err)
	}
	// B has no complete native owner evidence. It must not publish, and never
	// returns to finish its failed start. Its durable guard still protects peers.
	native := newID()
	_, _, err := b.store.Register("grok", native, "/fixture", nil)
	requireAdmissionRefusal(t, err)
	if _, err := b.store.session("grok:" + native); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unverified B was exposed", err)
	}
	fresh := &Service{Store: StoreAt(b.store.dir, WithRegistry(b.store.registry))}
	if err := fresh.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal("ownerless B permanently blocked A", err)
	}
	_, err = fresh.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: b.chat.ID, MessageID: newID(), Body: "A's single retry"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fresh.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: peer.ID, MessageID: newID(), Body: "peer is still held"})
	requireAdmissionRefusal(t, err)
}
