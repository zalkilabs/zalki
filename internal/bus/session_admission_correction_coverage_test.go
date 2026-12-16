package bus

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
)

// This fixture drives the real event-retention preparation and admission floor.
// Applying its already-prepared event/meta bytes with plain file writes keeps
// >12,288 events practical. It makes no new WAL/crash-durability claim; the
// separate integration test prepares only the first events this way, and sends the rest through production Store.Update and its WAL.
func appendCorrectionEvent(t *testing.T, store Store, grok bool) {
	t.Helper()
	writer := commitWriter{dir: store.dir}
	meta, _, err := writer.readMetadata()
	if err != nil {
		t.Fatal(err)
	}
	event := admissionTestEvent(meta.Last+1, grok).Event
	batch, err := writer.prepareEvents(nil, nil, event)
	if err != nil {
		t.Fatal(err)
	}
	for _, put := range batch.Puts[1:] {
		if err := os.WriteFile(filepath.Join(store.dir, put.Path), put.Data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, item := range batch.Deletes {
		if err := os.Remove(filepath.Join(store.dir, item.Path)); err != nil {
			t.Fatal(err)
		}
	}
}
func correctionFloorBytes(t *testing.T, store Store) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(store.dir, "admission", "grok-v1", "coverage.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func TestAdmissionCorrectionMoreThan12288UnrelatedEventsKeepIdleExemption(t *testing.T) {
	b := newAdmissionBed(t)
	before := correctionAdmissionBytes(t, b.store)[filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename())]
	checkpoints := 0
	prior := correctionFloorBytes(t, b.store)
	for range 12300 {
		appendCorrectionEvent(t, b.store, false)
		now := correctionFloorBytes(t, b.store)
		if !bytes.Equal(prior, now) {
			checkpoints++
			prior = now
		}
	}
	if checkpoints < 2 || checkpoints > 4 {
		t.Fatal("coverage was not batched at eviction", checkpoints)
	}
	after := correctionAdmissionBytes(t, b.store)[filepath.Join(b.store.dir, "admission", "grok-v1", admissionSubjectOf(b.chat).filename())]
	if !bytes.Equal(before, after) {
		t.Fatal("unrelated events rewrote the idle exemption")
	}
	if _, err := b.send(t, newID(), "idle healthy chat after 12300 unrelated events"); err != nil {
		t.Fatal(err)
	}
	t.Logf("12300 prepared unrelated events; %d actual eviction checkpoints", checkpoints)
}

func TestAdmissionCorrectionRetentionSkipsPendingAndPreservesItsPreimage(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	admissionOrphanPointer(t, files, b.chat, "owner-attachment")
	before := correctionAdmissionBytes(t, b.store)
	meta, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	// Require an advance and include a new unhandled registration effect. Neither
	// it nor a gap reset may replace U while its pointer's preimage is pending.
	floor := admissionEpochFloor(meta)
	if err := files.writeNamed("coverage.json", floor); err != nil {
		t.Fatal(err)
	}
	appendCorrectionEvent(t, b.store, true)
	meta, _, err = admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	floorBefore := correctionFloorBytes(t, b.store)
	retainAdmissionCoverageFiles(files, meta)
	if !bytes.Equal(floorBefore, correctionFloorBytes(t, b.store)) {
		t.Fatal("retention advanced while a preimage was pending")
	}
	// Only compare subject images; setting the test floor was deliberate.
	after := correctionAdmissionBytes(t, b.store)
	for path, raw := range before {
		if filepath.Base(path) != "coverage.json" && !bytes.Equal(raw, after[path]) {
			t.Fatal("retention destroyed a pending preimage")
		}
	}
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionCorrectionEvictionCheckpointFailureCannotFailCommit(t *testing.T) {
	b := newAdmissionBed(t)
	for range 4100 {
		appendCorrectionEvent(t, b.store, false)
	}
	files := admissionFilesFor(b.store)
	meta, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	// Put a valid floor exactly at the removed prefix, so this next eviction
	// needs an advance. The floor writer is then denied, not the core journal.
	at, err := admissionEventAt(b.store.dir, meta, meta.First)
	if err != nil {
		t.Fatal(err)
	}
	floor := admissionCoverage{admissionSchema, admissionCursor{meta.Epoch, meta.First, at.Event.ID}}
	if err := files.writeNamed("coverage.json", floor); err != nil {
		t.Fatal(err)
	}
	dir, _ := files.directory(false)
	correctionSetMode(t, dir, 0500)
	appendCorrectionEvent(t, b.store, false) // covered outgoing event, no checkpoint
	appendCorrectionEvent(t, b.store, false) // checkpoint fails, ordinary event commits
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	_, err = b.send(t, newID(), "checkpoint failure must become uncertainty")
	requireAdmissionRefusal(t, err)
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionCorrectionEvictionWithoutGrokEvidenceDoesNoCoverageIO(t *testing.T) {
	store := fixtureStore(t)
	_, _ = register(t, store, "codex")
	for range 4100 {
		appendCorrectionEvent(t, store, false)
	}
	if _, err := os.Lstat(filepath.Join(store.dir, "admission")); !os.IsNotExist(err) {
		t.Fatal("unrelated eviction created Grok evidence", err)
	}
}

func TestAdmissionCorrectionCheckpointCostAndWriteCount(t *testing.T) {
	b := newAdmissionBed(t)
	for range 4094 {
		appendCorrectionEvent(t, b.store, false)
	}
	files := admissionFilesFor(b.store)
	meta, _, err := admissionHead(b.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	// Force a needed but fully retained suffix; this is timing/effect measurement,
	// not an assertion about fsync duration or a positive cache.
	if err := files.writeNamed("coverage.json", admissionEpochFloor(meta)); err != nil {
		t.Fatal(err)
	}
	writes, syncs := 0, 0
	files.observe = func(kind string) {
		if kind == "write" || kind == "pending-write" {
			writes++
		}
	}
	files.syncDir = func(path string) error { syncs++; return fsutil.SyncDir(path) }
	start := time.Now()
	retainAdmissionCoverageFiles(files, meta)
	held := time.Since(start)
	if writes != 1 {
		t.Fatal("checkpoint was not one batched floor write", writes)
	}
	t.Logf("4096-event checkpoint: %s; %d atomic record write; %d explicit parent syncs (WriteAtomic canonical sync is also included in wall time)", held, writes, syncs)
	writes, syncs = 0, 0
	retainAdmissionCoverageFiles(files, meta)
	if writes != 0 || syncs != 0 {
		t.Fatal("covered eviction wrote or synced coverage again", writes, syncs)
	}
}
