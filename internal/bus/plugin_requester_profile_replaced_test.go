package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// replacedProfileChats registers four chats with a valid profile and an owner.
func replacedProfileChats(t *testing.T) (Store, []model.Session) {
	t.Helper()
	root := t.TempDir()
	store := profileFixtureStore(t, &root, nil)
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]model.Session, 0, 4)
	for range 4 {
		row, _ := register(t, store, "fourth")
		row.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
		path, _ := store.sessionPath(row.ID)
		if err := writeJSON(path, row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return store, rows
}

// stateDigest is the hash of every file of the state.
func stateDigest(t *testing.T, dir string) map[string]string {
	t.Helper()
	digest := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		digest[path] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func readProfileOf(t *testing.T, store Store, id, generation string) (PluginRequesterProfile, error) {
	t.Helper()
	var got PluginRequesterProfile
	var err error
	if readErr := WithJournalRead(store, func(v JournalView) error {
		got, err = v.RequesterProfile(id, generation, "external")
		return nil
	}); readErr != nil {
		t.Fatal(readErr)
	}
	return got, err
}

func wantProfileOf(t *testing.T, store Store, row model.Session) {
	t.Helper()
	got, err := readProfileOf(t, store, row.ID, row.Generation)
	checkExactRequesterProfile(t, got, row, err)
	checkRequesterProfileFields(t, got)
}

func wantNoProfileOf(t *testing.T, store Store, id, generation string) {
	t.Helper()
	got, err := readProfileOf(t, store, id, generation)
	if model.ErrorCodeOf(err) != model.CodeUnavailable || !reflect.DeepEqual(got, PluginRequesterProfile{}) {
		t.Fatalf("a replaced chat got a profile or another refusal: %+v %v", got, err)
	}
}

func TestRequesterProfileEndsWhenTheReplacementIsRecorded(t *testing.T) {
	store, rows := replacedProfileChats(t)
	old, next := rows[0], rows[1]
	wantProfileOf(t, store, old)
	wantProfileOf(t, store, old)
	before := stateDigest(t, store.dir)

	recordOnly(t, store, old, next, "")

	if record, replaced, err := replacementOf(store, old.ID); err != nil || !replaced || record.New.ID != next.ID {
		t.Fatalf("the record is not there: %+v %v %v", record, replaced, err)
	}
	cut := stateDigest(t, store.dir)
	if len(cut) != len(before)+1 {
		t.Fatalf("the record is not the only change: %d files before, %d after", len(before), len(cut))
	}
	wantNoProfileOf(t, store, old.ID, old.Generation)
	if !reflect.DeepEqual(cut, stateDigest(t, store.dir)) {
		t.Fatal("the refusal changed the state")
	}
	wantProfileOf(t, store, next)
}

func TestRequesterProfileOfAReplacedChatHidesAGenerationChange(t *testing.T) {
	store, rows := replacedProfileChats(t)
	old, next := rows[0], rows[1]
	if _, err := readProfileOf(t, store, old.ID, newID()); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatalf("a chat that is not replaced tells about a new generation: %v", err)
	}
	recordOnly(t, store, old, next, "")
	wantNoProfileOf(t, store, old.ID, newID())
}

func TestRequesterProfileStaysWhenOtherChatsAreReplaced(t *testing.T) {
	store, rows := replacedProfileChats(t)
	recordOnly(t, store, rows[2], rows[3], "")
	wantProfileOf(t, store, rows[0])
	wantProfileOf(t, store, rows[1])
}

func TestRequesterProfileOfACompletedReplacementIsRefused(t *testing.T) {
	store, rows := replacedProfileChats(t)
	wantProfileOf(t, store, rows[0])
	replaceChats(t, store, rows[0].ID, rows[1].ID, "")
	wantNoProfileOf(t, store, rows[0].ID, rows[0].Generation)
	wantProfileOf(t, store, rows[1])
}

func TestRequesterProfileRefusesWhenTheReplacementRecordCannotBeRead(t *testing.T) {
	store, rows := replacedProfileChats(t)
	wantProfileOf(t, store, rows[0])
	path := replacementFile(store, rows[0].ID)
	if err := privateDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantNoProfileOf(t, store, rows[0].ID, rows[0].Generation)
	wantProfileOf(t, store, rows[1])
}
