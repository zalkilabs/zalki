package bus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
)

func TestAdmissionAcceptedAttemptBypassesPartialPeerWriteFailure(t *testing.T) {
	for _, reply := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "reply"}[reply], func(t *testing.T) { runAcceptedAdmissionFault(t, reply) })
	}
}
func runAcceptedAdmissionFault(t *testing.T, reply bool) {
	t.Helper()
	b, peer, peerKey := correctionReadyPeers(t)
	id, body := newID(), "accepted outcome"
	request := SendRequest{Actor: b.chat.ID, Capability: b.key, To: peer.ID, MessageID: id, Body: body}
	attempt := ActivityAttempt{MessageID: id, Body: body}
	if reply {
		parent, err := b.service.Send(t.Context(), SendRequest{Actor: peer.ID, Capability: peerKey, To: b.chat.ID, MessageID: id, Body: "parent"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.service.Reply(t.Context(), ReplyRequest{Actor: b.chat.ID, Capability: b.key, MessageID: parent.ID, Body: body}); err != nil {
			t.Fatal(err)
		}
		attempt.Reply = true
	} else if _, err := b.service.Send(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	files := admissionFilesFor(b.store)
	incoming := admissionTestSession()
	incoming.Owner = &b.owner
	_, head, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := prepareAdmissionArrivalLocked(files, incoming, []admissionSubject{admissionSubjectOf(b.chat), admissionSubjectOf(peer)}, true, head, admissionBuild())
	if err != nil {
		t.Fatal(err)
	}
	before := correctionAdmissionBytes(t, b.store)
	writes := 0
	broken := files
	broken.replace = func(path string, data []byte) error {
		writes++
		if filepath.Base(path) == admissionSubjectOf(peer).filename() {
			return os.ErrPermission
		}
		return fsutil.WriteAtomic(path, data)
	}
	b.service.Store.admissionIO = &broken
	if err := b.service.ObserveActivity(b.chat.ID, b.key, attempt); err != nil {
		t.Fatal("accepted dispatch entered fallible recovery", err)
	}
	if writes != 0 {
		t.Fatal("accepted replay touched group recovery", writes)
	}
	requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
	// Positive control: the same fault really is reached by a fresh request,
	// after protecting A but before protecting the later peer.
	fresh := ActivityAttempt{MessageID: newID(), Body: "fresh external attempt"}
	requireAdmissionRefusal(t, b.service.ObserveActivity(b.chat.ID, b.key, fresh))
	protected, err := files.read(admissionSubjectOf(b.chat))
	if err != nil {
		t.Fatal(err)
	}
	if protected.Available || protected.Barrier != guard.Operation.Token {
		t.Fatal("fault did not exercise a partial peer-hold prefix")
	}
	if writes == 0 {
		t.Fatal("write fault was not exercised")
	}
}
