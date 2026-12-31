package bus

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

// unreadSyncs stands in for the directory syncs of the unread markers. It
// keeps, for each synced directory, the names the directory held at its last
// sync: these are the entries a crash cannot lose.
type unreadSyncs struct {
	store   Store
	durable map[string]map[string]bool
	order   []string
	// positions holds the position file content seen at each sync.
	positions []string
	fail      func(dir string) bool
}

func trackUnreadSyncs(t *testing.T, store Store) *unreadSyncs {
	t.Helper()
	k := &unreadSyncs{store: store, durable: map[string]map[string]bool{}}
	syncUnreadMarkers = func(dir string) error {
		k.order = append(k.order, dir)
		raw, _ := os.ReadFile(filepath.Join(store.dir, unreadMessagesDir, unreadPositionFile))
		k.positions = append(k.positions, string(raw))
		if k.fail != nil && k.fail(dir) {
			return errors.New("sync failed")
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		names := map[string]bool{}
		for _, entry := range entries {
			names[entry.Name()] = true
		}
		k.durable[dir] = names
		return nil
	}
	t.Cleanup(func() { syncUnreadMarkers = fsutil.SyncDir })
	return k
}

// crash removes what a crash can lose under unread/: every entry that was
// made after the last sync of its parent directory. The position file is kept
// when its folder survives, because that is the worse case for a reader.
func (k *unreadSyncs) crash(t *testing.T) {
	t.Helper()
	root := filepath.Join(k.store.dir, unreadMessagesDir)
	if !k.durable[k.store.dir][unreadMessagesDir] {
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		return
	}
	k.loseEntries(t, root)
}

func (k *unreadSyncs) loseEntries(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		switch {
		case entry.Name() == unreadPositionFile:
		case !k.durable[dir][entry.Name()]:
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		case entry.IsDir():
			k.loseEntries(t, path)
		}
	}
}

// unreadMarkers lists the marker names of one receiver in ID order.
func unreadMarkers(t *testing.T, store Store, receiver string) []string {
	t.Helper()
	dir, ok := unreadFolder(store, receiver)
	if !ok {
		t.Fatal("no marker folder for", receiver)
	}
	names, err := unreadMarkerNames(store, dir)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(names))
	for id := range names {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func requireUnreadMarkers(t *testing.T, f openFixture, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := unreadMarkers(t, f.store, f.target.ID); !slices.Equal(got, want) {
		t.Fatalf("unread markers = %v, want %v", got, want)
	}
}

// inbox is the target's default list_messages call.
func (f openFixture) inbox(t *testing.T, query MessageQuery) MessageBatch {
	t.Helper()
	query.Actor, query.Capability = f.target.ID, f.targetKey
	batch, err := inboxReads(f.store).readMessages(query)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func (f openFixture) requireInbox(t *testing.T, want ...string) MessageBatch {
	t.Helper()
	batch := f.inbox(t, MessageQuery{Limit: 100})
	got := messageIDs(batch.Messages)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("inbox = %v, want %v", got, want)
	}
	return batch
}

func messageIDs(items []model.Message) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

// save stores a record under the journal lock, as every writer does.
func (f openFixture) save(t *testing.T, msg model.Message) {
	t.Helper()
	if err := f.store.locked(func() error { return f.store.saveMessage(msg) }); err != nil {
		t.Fatal(err)
	}
}

// closedFor stores a submitted message to another receiver.
func (f openFixture) closedFor(t *testing.T, receiver model.Session) model.Message {
	t.Helper()
	msg := f.record(model.StatusSubmitted)
	msg.To, msg.TargetGeneration = receiver.ID, receiver.Generation
	f.save(t, msg)
	return msg
}

func journalHead(t *testing.T, store Store) eventHead {
	t.Helper()
	head, err := readEventHead(store)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// requirePositionAtHead checks that the unread position covers every event.
func requirePositionAtHead(t *testing.T, store Store) {
	t.Helper()
	head := journalHead(t, store)
	position, err := readUnreadPosition(store)
	if err != nil || position != (unreadPosition{Epoch: head.epoch, Sequence: head.last}) {
		t.Fatalf("unread position = %+v, %v; want the journal head %+v", position, err, head)
	}
}

// builtIndex runs one inbox read, which scans, writes the markers and the
// position.
func (f openFixture) builtIndex(t *testing.T) {
	t.Helper()
	f.inbox(t, MessageQuery{})
	requirePositionAtHead(t, f.store)
}

// catchUpAfter makes an inbox read move the position when more than n events
// follow it.
func catchUpAfter(t *testing.T, n uint64) {
	t.Helper()
	unreadCatchUpLimit = n
	t.Cleanup(func() { unreadCatchUpLimit = 256 })
}

func damage(t *testing.T, store Store, id string) (restore func()) {
	t.Helper()
	path := filepath.Join(store.dir, messagesDir, id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Written in place: the folder does not change, as after damage on disk.
	if err := os.WriteFile(path, []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func requireNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s exists (error %v)", path, err)
	}
}

// A save does no marker work for an unread record. After a record that is not
// unread it removes a marker, and it never makes a folder.
func TestSavingAMessageWritesNoUnreadMarker(t *testing.T) {
	f := newOpenFixture(t)
	first := f.closed(t)
	requireNoFile(t, filepath.Join(f.store.dir, unreadMessagesDir))
	f.builtIndex(t)
	requireUnreadMarkers(t, f, first.ID)

	second := f.closed(t)
	requireUnreadMarkers(t, f, first.ID)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, first.ID); err != nil {
		t.Fatal(err)
	}
	requireUnreadMarkers(t, f)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, second.ID); err != nil {
		t.Fatal(err)
	}
	other, otherKey := register(t, f.store, "codex")
	elsewhere := f.closedFor(t, other)
	if _, err := f.store.Ack(other.ID, otherKey, elsewhere.ID); err != nil {
		t.Fatal(err)
	}
	dir, _ := unreadFolder(f.store, other.ID)
	requireNoFile(t, dir)
	f.requireInbox(t)
}

// With a valid position the inbox read opens the caller's marked records and
// the records that events after the position name for the caller. The files of
// another receiver here are unreadable: a full scan would count them.
func TestInboxOpensOnlyTheCallersRecords(t *testing.T) {
	f := newOpenFixture(t)
	other, _ := register(t, f.store, "codex")
	first := f.closed(t)
	f.builtIndex(t)
	for range 30 {
		damage(t, f.store, f.closedFor(t, other).ID)
	}
	second := f.closed(t)
	batch := f.requireInbox(t, first.ID, second.ID)
	if batch.Unreadable != 0 {
		t.Fatalf("unreadable = %d, want 0: the read opened files of another receiver", batch.Unreadable)
	}
	if history := f.inbox(t, MessageQuery{History: true, Limit: 100}); history.Unreadable != 30 {
		t.Fatalf("history unreadable = %d, want 30", history.Unreadable)
	}
}

func (f openFixture) pages(t *testing.T, afterEach func()) (ids []string, more []bool) {
	t.Helper()
	query := MessageQuery{Limit: 3}
	for {
		batch := f.inbox(t, query)
		afterEach()
		ids = append(ids, messageIDs(batch.Messages)...)
		more = append(more, batch.More)
		if !batch.More {
			return ids, more
		}
		query.Cursor = batch.Messages[len(batch.Messages)-1].ID
	}
}

// The read from markers and events and the full scan show the same messages in
// the same order, page by page.
func TestInboxFromMarkersEqualsTheFullScan(t *testing.T) {
	f := newOpenFixture(t)
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for i := range 4 {
		f.queue(t, "pending", base.Add(time.Duration(7-i)*time.Second))
	}
	acked := f.closed(t)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, acked.ID); err != nil {
		t.Fatal(err)
	}
	f.save(t, f.record(model.StatusNotSent))
	f.builtIndex(t)
	for i := range 3 {
		f.queue(t, "pending", base.Add(time.Duration(3-i)*time.Second))
	}
	f.closed(t)
	earlier := f.record(model.StatusSubmitted)
	earlier.TargetGeneration = newID()
	f.save(t, earlier)
	other, _ := register(t, f.store, "codex")
	f.closedFor(t, other)

	position := positionPath(f.store)
	kept, err := os.ReadFile(position)
	if err != nil {
		t.Fatal(err)
	}
	markedIDs, markedMore := f.pages(t, func() {
		if now, _ := os.ReadFile(position); !bytes.Equal(now, kept) {
			t.Fatal("a read with a short tail wrote the position")
		}
	})
	// Each page of the scan must be a scan: remove the position it writes.
	_ = os.Remove(position)
	scanIDs, scanMore := f.pages(t, func() { _ = os.Remove(position) })
	if len(markedIDs) != 8 || !slices.Equal(markedIDs, scanIDs) || !slices.Equal(markedMore, scanMore) {
		t.Fatalf("marked read = %v %v\nfull scan   = %v %v", markedIDs, markedMore, scanIDs, scanMore)
	}
}

// A change after the position that makes a message unread again, and one that
// acknowledges a message, are both found through their events.
func TestEventsAfterThePositionDecideWithTheRecord(t *testing.T) {
	f := newOpenFixture(t)
	held := f.record(model.StatusApprovalBlocked)
	held.Held = true
	f.save(t, held)
	marked := f.closed(t)
	f.builtIndex(t)
	requireUnreadMarkers(t, f, marked.ID)

	held.Status, held.Held, held.Receipt = model.StatusAttempting, false, nil
	f.save(t, held)
	acked := f.closed(t)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, acked.ID); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t, held.ID, marked.ID)
	requireUnreadMarkers(t, f, marked.ID)
}

// A marker whose record is not unread is removed by the reader, after a sync
// of messages/. If that sync fails, the marker stays.
func TestInboxRemovesStaleUnreadMarkers(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.closed(t)
	f.builtIndex(t)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, msg.ID); err != nil {
		t.Fatal(err)
	}
	dir, _ := unreadFolder(f.store, f.target.ID)
	// The marker is back, as after a crash that lost its removal.
	if err := createMarkerFile(filepath.Join(dir, msg.ID)); err != nil {
		t.Fatal(err)
	}
	syncs := trackUnreadSyncs(t, f.store)
	messages := filepath.Join(f.store.dir, messagesDir)
	syncs.fail = func(dir string) bool { return dir == messages }
	f.requireInbox(t)
	requireUnreadMarkers(t, f, msg.ID)
	syncs.fail = nil
	f.requireInbox(t)
	requireUnreadMarkers(t, f)
	if !slices.Contains(syncs.order, messages) {
		t.Fatalf("messages/ was not synced before the marker was removed: %v", syncs.order)
	}
}

// With more events after the position than the limit, an inbox read writes the
// markers of every receiver and moves the position. With fewer it writes
// nothing.
func TestCatchUpMarksEveryReceiverAndMovesThePosition(t *testing.T) {
	f := newOpenFixture(t)
	other, _ := register(t, f.store, "codex")
	f.builtIndex(t)
	catchUpAfter(t, 3)
	mine := f.closed(t)
	theirs := f.closedFor(t, other)
	position, err := readUnreadPosition(f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t, mine.ID)
	if now, err := readUnreadPosition(f.store); err != nil || now != position {
		t.Fatalf("a read with a short tail moved the position: %+v, %v", now, err)
	}
	requireUnreadMarkers(t, f)

	gone := f.closed(t)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, gone.ID); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t, mine.ID)
	requirePositionAtHead(t, f.store)
	requireUnreadMarkers(t, f, mine.ID)
	if got := unreadMarkers(t, f.store, other.ID); !slices.Equal(got, []string{theirs.ID}) {
		t.Fatalf("markers of the other receiver = %v, want %s", got, theirs.ID)
	}
	f.requireInbox(t, mine.ID)
}

// One receiver's read moves the position past the messages of another
// receiver. After a crash that loses everything not synced, the other
// receiver still sees its messages: the read synced that folder, unread/ and
// the state folder before it wrote the position.
func TestCatchUpMakesOtherReceiversMarkersDurable(t *testing.T) {
	f := newOpenFixture(t)
	other, otherKey := register(t, f.store, "codex")
	syncs := trackUnreadSyncs(t, f.store)
	f.builtIndex(t)
	catchUpAfter(t, 1)
	theirs := f.closedFor(t, other)
	second := f.closedFor(t, other)
	before := len(syncs.positions)
	f.requireInbox(t)
	requirePositionAtHead(t, f.store)
	for _, seen := range syncs.positions[before+1:] {
		if seen != syncs.positions[before] {
			t.Fatal("the position was written before a sync returned")
		}
	}
	syncs.crash(t)
	batch, err := inboxReads(f.store).readMessages(MessageQuery{Actor: other.ID, Capability: otherKey})
	want := []string{theirs.ID, second.ID}
	slices.Sort(want)
	if got := messageIDs(batch.Messages); err != nil || !slices.Equal(sorted(got), want) {
		t.Fatalf("inbox of the other receiver after a crash = %v, %v; want %v", got, err, want)
	}
}

func sorted(ids []string) []string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return ids
}

// If a sync of the catch-up fails, the position does not move, a warning
// names the stop, and after a crash the message is still found by its event.
func TestAFailedSyncKeepsThePosition(t *testing.T) {
	for _, name := range []string{"receiver folder", "unread folder", "state folder"} {
		t.Run(name, func(t *testing.T) {
			f := newOpenFixture(t)
			var log bytes.Buffer
			f.store = f.store.With(WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
			syncs := trackUnreadSyncs(t, f.store)
			f.builtIndex(t)
			catchUpAfter(t, 1)
			first, second := f.closed(t), f.closed(t)
			position, err := readUnreadPosition(f.store)
			if err != nil {
				t.Fatal(err)
			}
			own, _ := unreadFolder(f.store, f.target.ID)
			failing := map[string]string{"receiver folder": own, "unread folder": filepath.Dir(own), "state folder": f.store.dir}[name]
			syncs.fail = func(dir string) bool { return dir == failing }
			f.requireInbox(t, first.ID, second.ID)
			if now, err := readUnreadPosition(f.store); err != nil || now != position {
				t.Fatalf("the position moved after a failed sync: %+v, %v", now, err)
			}
			if !strings.Contains(log.String(), "unread.index_not_stamped") {
				t.Fatalf("no warning for the failed sync: %s", log.String())
			}
			syncs.crash(t)
			syncs.fail = nil
			f.requireInbox(t, first.ID, second.ID)
			requirePositionAtHead(t, f.store)
		})
	}
}

// The position is the journal head from before the records were read. A
// message that the same lock hold saves after that point stays after the
// position, so the next read finds it.
func TestThePositionIsTheHeadFromBeforeTheScan(t *testing.T) {
	f := newOpenFixture(t)
	f.closed(t)
	added := f.record(model.StatusSubmitted)
	var head eventHead
	err := f.store.locked(func() error {
		var err error
		if head, err = readEventHead(f.store); err != nil {
			return err
		}
		_, err = scanUnreadMessages(f.store, head, func(visit func(string, model.Message, error) error) error {
			if err := f.store.eachMessage(visit); err != nil {
				return err
			}
			return f.store.saveMessage(added)
		}, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	position, err := readUnreadPosition(f.store)
	if err != nil || position.Sequence != head.last || journalHead(t, f.store).last <= head.last {
		t.Fatalf("position = %+v, %v; want sequence %d, below the head", position, err, head.last)
	}
	batch := f.inbox(t, MessageQuery{Limit: 100})
	if !slices.Contains(messageIDs(batch.Messages), added.ID) {
		t.Fatalf("the message saved after the scan is hidden: %v", messageIDs(batch.Messages))
	}
}

// zalki prune writes the markers and the position from its scan, and removes
// temporary position files. A dry run writes nothing.
func TestPruneRepairsUnreadMarkers(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.closed(t)
	leftover := filepath.Join(f.store.dir, unreadMessagesDir, ".position-1.tmp")
	if err := os.MkdirAll(filepath.Dir(leftover), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftover, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Prune(true, nil); err != nil {
		t.Fatal(err)
	}
	requireUnreadMarkers(t, f)
	requireNoFile(t, positionPath(f.store))
	if _, err := f.store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
	requireUnreadMarkers(t, f, msg.ID)
	requirePositionAtHead(t, f.store)
	requireNoFile(t, leftover)
}

// A save of a record that stays unread keeps its marker, also when the save
// has no event.
func TestSavingAnUnreadRecordKeepsItsMarker(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.closed(t)
	f.builtIndex(t)
	head := journalHead(t, f.store)
	msg.Body = "changed"
	f.save(t, msg)
	if journalHead(t, f.store) != head {
		t.Fatal("the fixture save wrote an event; the test needs a save without one")
	}
	requireUnreadMarkers(t, f, msg.ID)
	f.requireInbox(t, msg.ID)
}

// The position file is decoded strictly, and its epoch is an event journal
// epoch or empty with sequence 0.
func TestThePositionFileIsReadStrictly(t *testing.T) {
	f := newOpenFixture(t)
	f.builtIndex(t)
	for _, content := range []string{
		"", "{", "{}", "null", `{"epoch":""}`, `{"sequence":"0"}`, `{"epoch":null,"sequence":"0"}`, `{"epoch":"","sequence":null}`,
		`{"epoch":"","sequence":"0","more":1}`, `{"epoch":"x","sequence":"1"}`, `{"epoch":"","sequence":"5"}`,
	} {
		writePositionFile(t, f.store, content)
		if position, err := readUnreadPosition(f.store); err == nil {
			t.Errorf("position file %q was read as %+v", content, position)
		}
	}
	writePositionFile(t, f.store, `{"epoch":"","sequence":"0"}`)
	if position, err := readUnreadPosition(f.store); err != nil || position != (unreadPosition{}) {
		t.Errorf("the empty position was read as %+v, %v", position, err)
	}
}

// No position is written for a journal that was replaced since its head was
// read.
func TestThePositionIsNotWrittenForAnotherJournal(t *testing.T) {
	f := newOpenFixture(t)
	now := journalHead(t, f.store)
	for name, head := range map[string]eventHead{
		"other epoch":    {epoch: newID(), first: now.first, last: now.last},
		"head went back": {epoch: now.epoch, first: now.first, last: now.last + 1},
	} {
		err := f.store.locked(func() error {
			_, err := addUnreadMarkers(f.store, head, nil)
			return err
		})
		if !errors.Is(err, errUnreadJournalChanged) {
			t.Errorf("%s: error = %v, want a replaced journal", name, err)
		}
		requireNoFile(t, positionPath(f.store))
	}
}

// A file that appears in messages/ after the position, with no event, is not a
// record that Zalki wrote. The inbox does not count it until the next scan of
// every file; history and prune read every file.
func TestAFileWithNoEventIsCountedByTheNextFullScan(t *testing.T) {
	f := newOpenFixture(t)
	f.builtIndex(t)
	stray := newID()
	if err := os.WriteFile(filepath.Join(f.store.dir, messagesDir, stray+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := f.inbox(t, MessageQuery{}).Unreadable; got != 0 {
		t.Errorf("inbox counted %d unreadable files before a full scan, want 0", got)
	}
	if got := f.inbox(t, MessageQuery{History: true}).Unreadable; got != 1 {
		t.Errorf("history counted %d unreadable files, want 1", got)
	}
	if _, err := f.store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.inbox(t, MessageQuery{}).Unreadable; got != 1 {
		t.Errorf("inbox counted %d unreadable files after prune, want 1", got)
	}
}

// An unreadable record that an event after the position names gets a marker
// in the folder of the event's receiver. The position moves, the receiver
// counts the file, and sees the message when the file reads again.
func TestAnUnreadableRecordAfterThePositionDoesNotStopIt(t *testing.T) {
	f := newOpenFixture(t)
	f.builtIndex(t)
	catchUpAfter(t, 1)
	bad, good := f.closed(t), f.closed(t)
	restore := damage(t, f.store, bad.ID)
	if batch := f.requireInbox(t, good.ID); batch.Unreadable != 1 {
		t.Fatalf("unreadable = %d, want 1", batch.Unreadable)
	}
	requirePositionAtHead(t, f.store)
	requireUnreadMarkers(t, f, bad.ID, good.ID)
	if batch := f.requireInbox(t, good.ID); batch.Unreadable != 1 {
		t.Fatalf("unreadable on the next read = %d, want 1", batch.Unreadable)
	}
	restore()
	f.requireInbox(t, bad.ID, good.ID)
}

// A record that was deleted after its event needs no marker and does not stop
// the position.
func TestAMissingRecordAfterThePositionIsSkipped(t *testing.T) {
	f := newOpenFixture(t)
	f.builtIndex(t)
	catchUpAfter(t, 1)
	gone, kept := f.closed(t), f.closed(t)
	if err := os.Remove(filepath.Join(f.store.dir, messagesDir, gone.ID+".json")); err != nil {
		t.Fatal(err)
	}
	if batch := f.requireInbox(t, kept.ID); batch.Unreadable != 0 {
		t.Fatalf("unreadable = %d, want 0", batch.Unreadable)
	}
	requirePositionAtHead(t, f.store)
	requireUnreadMarkers(t, f, kept.ID)
}

// A file that a full scan cannot read gets a marker in the shared folder, and
// the position is still written. Every caller counts the file. When it reads
// again its receiver sees it, also if another caller read first; the marker
// goes when the message is acknowledged.
func TestAnUnreadableFileInAScanDoesNotStopThePosition(t *testing.T) {
	f := newOpenFixture(t)
	other, otherKey := register(t, f.store, "codex")
	bad := f.closedFor(t, other)
	restore := damage(t, f.store, bad.ID)
	shared := filepath.Join(unreadableFolder(f.store), bad.ID)
	for range 2 {
		if batch := f.requireInbox(t); batch.Unreadable != 1 {
			t.Fatalf("unreadable = %d, want 1", batch.Unreadable)
		}
		requirePositionAtHead(t, f.store)
	}
	if _, err := os.Lstat(shared); err != nil {
		t.Fatal("no marker for the unreadable file:", err)
	}
	restore()
	if batch := f.requireInbox(t); batch.Unreadable != 0 {
		t.Fatalf("unreadable after the file reads again = %d, want 0", batch.Unreadable)
	}
	if _, err := os.Lstat(shared); err != nil {
		t.Fatal("a read by another caller removed the marker of an unread message:", err)
	}
	otherQuery := MessageQuery{Actor: other.ID, Capability: otherKey}
	batch, err := inboxReads(f.store).readMessages(otherQuery)
	if got := messageIDs(batch.Messages); err != nil || !slices.Equal(got, []string{bad.ID}) {
		t.Fatalf("inbox of the receiver = %v, %v; want %s", got, err, bad.ID)
	}
	if _, err := f.store.Ack(other.ID, otherKey, bad.ID); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t)
	requireNoFile(t, shared)
}

// A file in messages/ whose name is no message ID can hold no message. A full
// scan counts it; it gets no marker and the position is still written, so the
// next read does not count it.
func TestAFileThatIsNoMessageDoesNotStopThePosition(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.closed(t)
	if err := os.WriteFile(filepath.Join(f.store.dir, messagesDir, "notes.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if batch := f.requireInbox(t, msg.ID); batch.Unreadable != 1 {
		t.Fatalf("unreadable in the scan = %d, want 1", batch.Unreadable)
	}
	requirePositionAtHead(t, f.store)
	if batch := f.requireInbox(t, msg.ID); batch.Unreadable != 0 {
		t.Fatalf("unreadable in the marker read = %d, want 0", batch.Unreadable)
	}
}

// A receiver folder that is not private stops the position. The stop is
// logged and reads stay correct.
func TestAMarkerFolderThatIsNotPrivateStopsThePosition(t *testing.T) {
	f := newOpenFixture(t)
	var log bytes.Buffer
	f.store = f.store.With(WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	f.builtIndex(t)
	catchUpAfter(t, 1)
	first, second := f.closed(t), f.closed(t)
	position, err := readUnreadPosition(f.store)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := unreadFolder(f.store, f.target.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.requireInbox(t, first.ID, second.ID)
	}
	if now, err := readUnreadPosition(f.store); err != nil || now != position {
		t.Fatalf("the position moved: %+v, %v", now, err)
	}
	if got := strings.Count(log.String(), "unread.index_not_stamped"); got != 2 {
		t.Fatalf("warnings = %d, want one for each read:\n%s", got, log.String())
	}
}

// A journal without events has the position of epoch "" and sequence 0. The
// epoch that the journal reader makes up for an empty journal is never stored.
// The first event then is not covered: one full scan follows.
func TestThePositionOfAnEmptyJournal(t *testing.T) {
	store := fixtureStore(t)
	err := store.locked(func() error {
		head, err := readEventHead(store)
		if err != nil || head != (eventHead{}) {
			t.Fatalf("head of an empty journal = %+v, %v", head, err)
		}
		_, err = scanUnreadMessages(store, head, store.eachMessage, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	position, err := readUnreadPosition(store)
	if err != nil || position != (unreadPosition{}) {
		t.Fatalf("position = %+v, %v; want the empty one", position, err)
	}
	if _, events, err := validUnreadTail(store, journalHead(t, store)); err != nil || events != 0 {
		t.Fatalf("tail of an empty journal = %d events, %v", events, err)
	}
	// An empty object is not the position of an empty journal: such a state
	// can hold messages from before the journal.
	for _, content := range []string{"{}", "null"} {
		writePositionFile(t, store, content)
		if _, _, err := validUnreadTail(store, journalHead(t, store)); !errors.Is(err, errUnreadPositionInvalid) {
			t.Fatalf("position file %q on an empty journal: error = %v", content, err)
		}
	}
	writePositionFile(t, store, `{"epoch":"","sequence":"0"}`)
	register(t, store, "codex")
	if _, _, err := validUnreadTail(store, journalHead(t, store)); !errors.Is(err, errUnreadPositionInvalid) {
		t.Fatalf("after the first event: error = %v, want a position that is not valid", err)
	}
}

func TestWhichPositionsAJournalHolds(t *testing.T) {
	epoch := newID()
	head := eventHead{epoch: epoch, first: 10, last: 20}
	for _, c := range []struct {
		position unreadPosition
		want     bool
	}{
		{unreadPosition{epoch, 9}, true},
		{unreadPosition{epoch, 20}, true},
		{unreadPosition{epoch, 8}, false},
		{unreadPosition{epoch, 21}, false},
		{unreadPosition{newID(), 15}, false},
		{unreadPosition{}, false},
	} {
		if got := headHolds(head, c.position); got != c.want {
			t.Errorf("headHolds(%+v) = %v, want %v", c.position, got, c.want)
		}
	}
	if headHolds(eventHead{}, unreadPosition{epoch, 1}) {
		t.Error("an empty journal holds a position of an epoch")
	}
}

// evictEvents removes the n oldest events as the journal does when it is full.
func evictEvents(t *testing.T, store Store, n uint64) {
	t.Helper()
	metadata, _, err := (commitWriter{dir: store.dir}).readMetadata()
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		path := filepath.Join(store.dir, eventRecordPath(metadata.First))
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		metadata.First++
		metadata.Count--
		metadata.Bytes -= uint64(info.Size())
	}
	raw, err := encodeStateJSON(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dir, eventMetaPath), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func positionPath(store Store) string {
	return filepath.Join(store.dir, unreadMessagesDir, unreadPositionFile)
}

func writePositionFile(t *testing.T, store Store, content string) {
	t.Helper()
	if err := os.WriteFile(positionPath(store), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// earlyPosition writes a valid position at the first event of the journal.
func earlyPosition(t *testing.T, store Store) eventHead {
	t.Helper()
	head := journalHead(t, store)
	writePositionFile(t, store, `{"epoch":"`+head.epoch+`","sequence":"1"}`)
	return head
}

// damageEventOfFirstMessage makes the event of the first of two messages
// unreadable: the event before the last one.
func damageEventOfFirstMessage(t *testing.T, store Store) {
	t.Helper()
	head := earlyPosition(t, store)
	if err := os.WriteFile(filepath.Join(store.dir, eventRecordPath(head.last-1)), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
}

func moveUnreadFolderAway(t *testing.T, store Store) {
	t.Helper()
	root := filepath.Join(store.dir, unreadMessagesDir)
	if err := os.Rename(root, root+"-away"); err != nil {
		t.Fatal(err)
	}
}

// untrustedPositions are ways to leave a position that a reader must not trust.
func untrustedPositions() map[string]func(t *testing.T, store Store) {
	return map[string]func(t *testing.T, store Store){
		"no position": func(_ *testing.T, store Store) { _ = os.Remove(positionPath(store)) },
		"empty file":  func(t *testing.T, store Store) { t.Helper(); writePositionFile(t, store, "") },
		"not json":    func(t *testing.T, store Store) { t.Helper(); writePositionFile(t, store, "{") },
		"no fields":   func(t *testing.T, store Store) { t.Helper(); writePositionFile(t, store, "{}") },
		"null":        func(t *testing.T, store Store) { t.Helper(); writePositionFile(t, store, "null") },
		"unknown field": func(t *testing.T, store Store) {
			t.Helper()
			writePositionFile(t, store, `{"epoch":"","sequence":"0","more":1}`)
		},
		"other epoch": func(t *testing.T, store Store) {
			t.Helper()
			writePositionFile(t, store, `{"epoch":"`+newID()+`","sequence":"1"}`)
		},
		"epoch is no id": func(t *testing.T, store Store) {
			t.Helper()
			writePositionFile(t, store, `{"epoch":"x","sequence":"1"}`)
		},
		"above the head": func(t *testing.T, store Store) {
			t.Helper()
			writePositionFile(t, store, `{"epoch":"`+journalHead(t, store).epoch+`","sequence":"99999"}`)
		},
		"evicted": func(t *testing.T, store Store) {
			t.Helper()
			earlyPosition(t, store)
			evictEvents(t, store, 3)
		},
		"event unreadable":         damageEventOfFirstMessage,
		"marker folder moved away": moveUnreadFolderAway,
	}
}

// With a position that cannot be trusted the inbox read scans every file. The
// marker of the unread message is removed by hand first, so only a full scan
// finds it. After the scan the position is valid again.
func TestAPositionThatCannotBeTrustedMeansAFullScan(t *testing.T) {
	for name, breakIt := range untrustedPositions() {
		t.Run(name, func(t *testing.T) {
			f := newOpenFixture(t)
			msg := f.closed(t)
			f.closed(t)
			f.builtIndex(t)
			dir, _ := unreadFolder(f.store, f.target.ID)
			if err := os.Remove(filepath.Join(dir, msg.ID)); err != nil {
				t.Fatal(err)
			}
			breakIt(t, f.store)
			batch := f.inbox(t, MessageQuery{Limit: 100})
			if !slices.Contains(messageIDs(batch.Messages), msg.ID) {
				t.Fatalf("the message is hidden: inbox = %v", messageIDs(batch.Messages))
			}
			requirePositionAtHead(t, f.store)
		})
	}
}

// An address that is no session, and a plugin's own inbox address, have no
// marker folder.
func TestOnlySessionsHaveAnUnreadFolder(t *testing.T) {
	f := newOpenFixture(t)
	for _, receiver := range []string{"plugin:" + newID(), "codex", ""} {
		if dir, ok := unreadFolder(f.store, receiver); ok {
			t.Errorf("unreadFolder(%q) = %s", receiver, dir)
		}
	}
	if _, ok := unreadFolder(f.store, f.target.ID); !ok {
		t.Error("a session has no unread folder")
	}
}

// The unread folder must be private before a marker is written into it.
func TestUnreadMarkerFolderMustBePrivate(t *testing.T) {
	f := newOpenFixture(t)
	f.closed(t)
	root := filepath.Join(f.store.dir, unreadMessagesDir)
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	f.inbox(t, MessageQuery{})
	requireNoFile(t, filepath.Join(root, unreadPositionFile))
	dir, _ := unreadFolder(f.store, f.target.ID)
	requireNoFile(t, dir)
}

// A message folder that can be entered but not listed must not count as a
// complete scan with no messages: the read fails, no position is written, and
// the message is shown when the folder can be listed again.
func TestAMessageFolderThatCannotBeListedWritesNoPosition(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.closed(t)
	dir := filepath.Join(f.store.dir, messagesDir)
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); !os.IsPermission(err) {
		t.Skip("this user can list a folder without read permission")
	}
	_, err := inboxReads(f.store).readMessages(MessageQuery{Actor: f.target.ID, Capability: f.targetKey})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("inbox read of a folder that cannot be listed: error = %v, want a permission error", err)
	}
	requireNoFile(t, filepath.Join(f.store.dir, unreadMessagesDir, unreadPositionFile))
	_, err = inboxReads(f.store).readMessages(MessageQuery{Actor: f.target.ID, Capability: f.targetKey, History: true})
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("history read of a folder that cannot be listed: error = %v, want a permission error", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t, msg.ID)
	requirePositionAtHead(t, f.store)
}

// unreadReads counts the record and event reads of inbox reads.
type unreadReads struct {
	records map[string]int
	events  int
}

func countUnreadReads(t *testing.T) *unreadReads {
	t.Helper()
	k := &unreadReads{records: map[string]int{}}
	readUnreadRecord = func(s Store, id string) (model.Message, error) {
		k.records[id]++
		return s.message(id)
	}
	readUnreadEvent = func(s Store, epoch string, sequence uint64) (model.Event, error) {
		k.events++
		return readEventAt(s, epoch, sequence)
	}
	t.Cleanup(func() {
		readUnreadRecord = func(s Store, id string) (model.Message, error) { return s.message(id) }
		readUnreadEvent = readEventAt
	})
	return k
}

// A read with a catch-up opens each record once: a record of the caller that
// has a marker and several events, a record of the caller with one event, and
// a record of another receiver. The next read opens no event file.
func TestACatchUpReadsEachRecordOnce(t *testing.T) {
	f := newOpenFixture(t)
	other, _ := register(t, f.store, "codex")
	marked := f.closed(t)
	f.builtIndex(t)
	requireUnreadMarkers(t, f, marked.ID)
	before := journalHead(t, f.store).last
	if _, err := f.store.Ack(f.target.ID, f.targetKey, marked.ID); err != nil {
		t.Fatal(err)
	}
	marked.Status = model.StatusPendingActivity
	f.save(t, marked)
	if journalHead(t, f.store).last < before+2 {
		t.Fatal("the fixture wrote fewer than two events for one message")
	}
	mine, theirs := f.closed(t), f.closedFor(t, other)
	catchUpAfter(t, 1)
	reads := countUnreadReads(t)
	f.inbox(t, MessageQuery{})
	requirePositionAtHead(t, f.store)
	for name, id := range map[string]string{"marker and events": marked.ID, "one event": mine.ID, "another receiver": theirs.ID} {
		if reads.records[id] != 1 {
			t.Errorf("%s: the record was read %d times, want 1", name, reads.records[id])
		}
	}
	if reads.events == 0 {
		t.Fatal("the catch-up read no event")
	}
	reads.events = 0
	f.inbox(t, MessageQuery{})
	if reads.events != 0 {
		t.Errorf("the read after the catch-up read %d events, want 0", reads.events)
	}
}

// A marker that cannot be created stops the position. The stop is logged and
// the read stays correct.
func TestAMarkerThatCannotBeCreatedStopsThePosition(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	f := newOpenFixture(t)
	var log bytes.Buffer
	f.store = f.store.With(WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	kept := f.closed(t)
	f.builtIndex(t)
	catchUpAfter(t, 1)
	first, second := f.closed(t), f.closed(t)
	position, err := readUnreadPosition(f.store)
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := unreadFolder(f.store, f.target.ID)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	f.requireInbox(t, kept.ID, first.ID, second.ID)
	if now, err := readUnreadPosition(f.store); err != nil || now != position {
		t.Fatalf("the position moved: %+v, %v", now, err)
	}
	if got := strings.Count(log.String(), "unread.index_not_stamped"); got != 1 {
		t.Fatalf("warnings = %d, want 1:\n%s", got, log.String())
	}
}

// A marker folder that its owner cannot list is still a private folder and no
// link, so the folder checks pass. The inbox read must then scan every file,
// not fail.
func TestAMarkerFolderThatCannotBeListedMeansAFullScan(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	t.Run("receiver folder", func(t *testing.T) {
		requireAFullScanWithoutAMarkerList(t, func(f openFixture) string {
			dir, _ := unreadFolder(f.store, f.target.ID)
			return dir
		})
	})
	t.Run("folder of unreadable files", func(t *testing.T) {
		requireAFullScanWithoutAMarkerList(t, func(f openFixture) string {
			dir := unreadableFolder(f.store)
			if err := privateDir(dir); err != nil {
				t.Fatal(err)
			}
			return dir
		})
	})
}

// requireAFullScanWithoutAMarkerList builds the index, takes the right to list
// one marker folder away, and checks that the inbox read scans every file and
// shows the unread messages. With the mode restored, the inbox from the markers
// must equal a full scan.
func requireAFullScanWithoutAMarkerList(t *testing.T, folder func(openFixture) string) {
	t.Helper()
	f := newOpenFixture(t)
	var log bytes.Buffer
	f.store = f.store.With(WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	first, second := f.closed(t), f.closed(t)
	f.builtIndex(t)
	dir := folder(f)
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Fatal("the marker folder can still be listed")
	}
	log.Reset()
	f.requireInbox(t, first.ID, second.ID)
	if !strings.Contains(log.String(), "unread.index_scan") {
		t.Fatalf("no full scan was logged:\n%s", log.String())
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if got := requireInboxEqualsAFullScan(t, f); !slices.Equal(got, sorted([]string{first.ID, second.ID})) {
		t.Fatalf("inbox = %v, want the two unread messages", got)
	}
}

// requireInboxEqualsAFullScan reads the target's inbox from the markers and
// the events, removes the position, and reads it again from every file.
func requireInboxEqualsAFullScan(t *testing.T, f openFixture) []string {
	t.Helper()
	got := sorted(messageIDs(f.inbox(t, MessageQuery{Limit: 100}).Messages))
	if err := os.Remove(positionPath(f.store)); err != nil {
		t.Fatal(err)
	}
	want := sorted(messageIDs(f.inbox(t, MessageQuery{Limit: 100}).Messages))
	if !slices.Equal(got, want) {
		t.Fatalf("inbox from markers and events = %v, from every file = %v", got, want)
	}
	return got
}

// zalki prune writes the position from its scan and then settles messages in
// the same lock hold. The position is the head from before the scan, so the
// events of the settlement stay after it: the next catch-up reads the settled
// record and marks it. The inbox itself does not show a message for an
// earlier generation of the chat.
func TestPruneSettlesAfterItWroteThePosition(t *testing.T) {
	f := newOpenFixture(t)
	msg := f.queue(t, "queued for an earlier generation", time.Now())
	f.rewrite(t, msg.ID, func(current *model.Message) { current.TargetGeneration = newID() })
	before := journalHead(t, f.store).last
	if _, err := f.store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
	settled, err := f.store.message(msg.ID)
	if err != nil || settled.Status == msg.Status {
		t.Fatalf("prune did not settle the message: %+v, %v", settled.Status, err)
	}
	position, err := readUnreadPosition(f.store)
	if err != nil || position.Sequence != before || journalHead(t, f.store).last <= before {
		t.Fatalf("position = %+v, %v; want sequence %d, below the head %d", position, err, before, journalHead(t, f.store).last)
	}
	later := f.closed(t)
	catchUpAfter(t, 1)
	reads := countUnreadReads(t)
	f.requireInbox(t, later.ID)
	requirePositionAtHead(t, f.store)
	if reads.records[msg.ID] != 1 || !unreadMessage(settled) {
		t.Fatalf("the settled record was read %d times; it waits = %t", reads.records[msg.ID], unreadMessage(settled))
	}
	requireUnreadMarkers(t, f, msg.ID, later.ID)
	requireInboxEqualsAFullScan(t, f)
}

// Replacing a chat settles its waiting messages with no scan for the markers.
// Their events are after the position: the inbox of another chat is the same
// from the markers as from every file, and the next catch-up marks the
// settled message for its receiver.
func TestAReplacementKeepsTheMarkersComplete(t *testing.T) {
	f := newOpenFixture(t)
	old, _ := register(t, f.store, "codex")
	next, _ := register(t, f.store, "codex")
	early := f.closed(t)
	f.builtIndex(t)
	waiting, _, _, err := f.store.ReserveMessage(SendRequest{Actor: f.sender.ID, Capability: f.key, To: old.ID, MessageID: newID(), Body: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	late := f.closed(t)
	replaceChats(t, f.store, old.ID, next.ID, "")
	settled, err := f.store.message(waiting.ID)
	if err != nil || settled.Status != model.StatusUnknownTimeout {
		t.Fatalf("the waiting message was not settled: %+v, %v", settled.Status, err)
	}
	catchUpAfter(t, 1)
	if got := requireInboxEqualsAFullScan(t, f); !slices.Equal(got, sorted([]string{early.ID, late.ID})) {
		t.Fatalf("inbox = %v, want %s and %s", got, early.ID, late.ID)
	}
	requirePositionAtHead(t, f.store)
	if got, waits := unreadMarkers(t, f.store, old.ID), unreadMessage(settled); slices.Contains(got, waiting.ID) != waits {
		t.Fatalf("markers of the replaced chat = %v; the settled message waits = %t", got, waits)
	}
}

// linkFolderAway replaces a folder with a link to a folder outside the state
// folder that holds one file, named like a message ID, and returns that file.
func linkFolderAway(t *testing.T, dir, name string) string {
	t.Helper()
	outside := t.TempDir()
	sentinel := filepath.Join(outside, name)
	if err := os.WriteFile(sentinel, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	return sentinel
}

func requireFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("a file outside the state folder was removed: %v", err)
	}
}

// A receiver folder that is a link is never followed. An acknowledgement and
// an inbox read remove nothing behind it, the read falls back to every file,
// and no position is trusted with it.
func TestAReceiverFolderThatIsALinkIsNotFollowed(t *testing.T) {
	f := newOpenFixture(t)
	kept, gone := f.closed(t), f.closed(t)
	f.builtIndex(t)
	dir, _ := unreadFolder(f.store, f.target.ID)
	sentinel := linkFolderAway(t, dir, gone.ID)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, gone.ID); err != nil {
		t.Fatal(err)
	}
	requireFile(t, sentinel)
	for range 2 {
		f.requireInbox(t, kept.ID)
	}
	requireFile(t, sentinel)
	err := f.store.locked(func() error {
		dropStaleUnreadMarkers(f.store, dir, []string{gone.ID})
		if names, err := unreadMarkerNames(f.store, dir); err == nil {
			t.Errorf("the markers behind a link were listed: %v", names)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	requireFile(t, sentinel)
}

// The folder of unreadable files is not followed when it is a link: the file
// that a scan could not read is still counted, from a scan of every file.
func TestTheFolderOfUnreadableFilesThatIsALinkIsNotFollowed(t *testing.T) {
	f := newOpenFixture(t)
	bad, gone := f.closed(t), f.closed(t)
	damage(t, f.store, bad.ID)
	f.builtIndex(t)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, gone.ID); err != nil {
		t.Fatal(err)
	}
	sentinel := linkFolderAway(t, unreadableFolder(f.store), gone.ID)
	for range 2 {
		if batch := f.requireInbox(t); batch.Unreadable != 1 {
			t.Fatalf("unreadable = %d, want 1", batch.Unreadable)
		}
	}
	requireFile(t, sentinel)
}

// An unread/ folder that is a link is not trusted and nothing behind it is
// removed: the position and the markers in its target are not used, and prune
// leaves a temporary file there alone.
func TestAnUnreadFolderThatIsALinkIsNotFollowed(t *testing.T) {
	f := newOpenFixture(t)
	kept := f.closed(t)
	f.builtIndex(t)
	root := filepath.Join(f.store.dir, unreadMessagesDir)
	outside := filepath.Join(t.TempDir(), "unread")
	if err := os.Rename(root, outside); err != nil {
		t.Fatal(err)
	}
	dir, _ := unreadFolder(f.store, f.target.ID)
	if err := os.Remove(filepath.Join(outside, filepath.Base(dir), kept.ID)); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(outside, ".position-1.tmp")
	if err := os.WriteFile(leftover, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t, kept.ID)
	if _, err := f.store.Ack(f.target.ID, f.targetKey, kept.ID); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t)
	if _, err := f.store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
	requireFile(t, leftover)
	requireFile(t, filepath.Join(outside, unreadPositionFile))
}

// The position file is not read through an unread folder that is a link, also
// when a valid position is behind the link.
func TestThePositionIsNotReadThroughALinkedUnreadFolder(t *testing.T) {
	f := newOpenFixture(t)
	f.closed(t)
	f.builtIndex(t)
	position, err := readUnreadPosition(f.store)
	if err != nil || position == (unreadPosition{}) {
		t.Fatalf("position before the link = %+v, %v", position, err)
	}
	root := filepath.Join(f.store.dir, unreadMessagesDir)
	outside := filepath.Join(t.TempDir(), "unread")
	if err := os.Rename(root, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, unreadPositionFile)); err != nil || len(raw) == 0 {
		t.Fatalf("the position behind the link = %q, %v", raw, err)
	}
	if got, err := readUnreadPosition(f.store); err == nil {
		t.Fatalf("position through a linked folder = %+v, want an error", got)
	}
	// The marker list refuses the linked folder by itself too.
	dir, _ := unreadFolder(f.store, f.target.ID)
	if names, err := unreadMarkerNames(f.store, dir); err == nil {
		t.Fatalf("markers through a linked folder = %v, want an error", names)
	}
}

// Markers are not removed through an unread folder that is a link: neither the
// removal after a save nor the removal of stale markers touches the file behind
// the link.
func TestMarkersAreNotRemovedThroughALinkedUnreadFolder(t *testing.T) {
	removals := map[string]func(f openFixture, dir, id string){
		"after a save":  func(f openFixture, _, id string) { dropUnreadMarker(f.store, f.target.ID, id) },
		"stale markers": func(f openFixture, dir, id string) { dropStaleUnreadMarkers(f.store, dir, []string{id}) },
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			f := newOpenFixture(t)
			kept := f.closed(t)
			f.builtIndex(t)
			root := filepath.Join(f.store.dir, unreadMessagesDir)
			outside := filepath.Join(t.TempDir(), "unread")
			if err := os.Rename(root, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, root); err != nil {
				t.Fatal(err)
			}
			dir, _ := unreadFolder(f.store, f.target.ID)
			marker := filepath.Join(outside, filepath.Base(dir), kept.ID)
			requireFile(t, marker)
			remove(f, dir, kept.ID)
			requireFile(t, marker)
		})
	}
}

// A catch-up that another caller pays marks an unreadable record of a receiver
// from its event, and skips a record that is missing.
func TestCatchUpForRecordsOfAnotherReceiver(t *testing.T) {
	f := newOpenFixture(t)
	other, _ := register(t, f.store, "codex")
	f.builtIndex(t)
	catchUpAfter(t, 1)
	bad, missing := f.closedFor(t, other), f.closedFor(t, other)
	damage(t, f.store, bad.ID)
	if err := os.Remove(filepath.Join(f.store.dir, messagesDir, missing.ID+".json")); err != nil {
		t.Fatal(err)
	}
	f.requireInbox(t)
	requirePositionAtHead(t, f.store)
	if got := unreadMarkers(t, f.store, other.ID); !slices.Equal(got, []string{bad.ID}) {
		t.Fatalf("markers of the other receiver = %v, want %s", got, bad.ID)
	}
}
