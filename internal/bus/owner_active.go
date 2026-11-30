package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// One client process can hold several chats, but only one is on screen. A
// client that declares TracksActiveChat leaves a small record per owner process
// that names the chat of the last start or model call. A message may wake a chat
// only while its record names it: a woken chat that is not on screen runs turns
// that the user cannot see.
//
// The record is written by the start and activity hooks only. A stop hook can
// come late from a chat that was left, so it never moves the screen.
const (
	ownerRecordsDir  = "owners"
	maxOwnerRecords  = 64
	ownerRecordLimit = 1024
)

// ownerRecord is what a hook leaves for its owner process. It has no schema
// field: a record that does not decode strictly is ignored.
type ownerRecord struct {
	Active string `json:"active"`
	At     string `json:"at"`
}

func ownerRecordPath(dir, kind string, owner model.ProcessRef) string {
	start := sha256.Sum256([]byte(owner.Start))
	return filepath.Join(dir, ownerRecordsDir, fmt.Sprintf("%s-%d-%s.json", kind, owner.PID, hex.EncodeToString(start[:6])))
}

// observeCallerOwner finds the client process above this process, the same way
// a hook finds its owner. Tests replace it.
var observeCallerOwner = func(s Store, kind string) *model.ProcessRef { return s.nativeOwner(kind) }

// CallerOwner is the client process above the caller of kind, found the way a
// hook finds its owner, or nil when there is none.
func (s Store) CallerOwner(kind string) *model.ProcessRef { return observeCallerOwner(s, kind) }

// OwnerAlive reports whether the client process owner still runs. A process that
// cannot be inspected counts as alive: only proof of an exit says it has gone.
func (s Store) OwnerAlive(owner model.ProcessRef) bool {
	return processLiveness(&owner) != model.LivenessExited
}

// isOwnerProcess says whether two owner records name one process.
func isOwnerProcess(a, b *model.ProcessRef) bool {
	return a != nil && b != nil && a.PID == b.PID && a.Start == b.Start && a.Start != ""
}

// ownerEventMoves says whether a hook event shows which chat is on screen.
func ownerEventMoves(event string) bool { return event == "SessionStart" || event == "Activity" }

// recordActiveChat notes the chat of a hook for its owner process. Problems are
// logged: a record that is missing only keeps a chat from being woken.
func recordActiveChat(s Store, kind, actor, event string) {
	if !ownerEventMoves(event) {
		return
	}
	adapter, err := s.registry.Lookup(kind)
	if err != nil || !adapter.Descriptor().Lifecycle.TracksActiveChat {
		return
	}
	var owner *model.ProcessRef
	err = s.readLocked(func() error {
		v, err := s.session(actor)
		if err == nil {
			owner = v.Owner
		}
		return err
	})
	// Only a hook that runs under the chat's own recorded owner may move the
	// screen. A hook with no client process above it, or under another one, is not
	// the chat's client.
	if err == nil && isOwnerProcess(owner, observeCallerOwner(s, kind)) {
		err = writeOwnerRecord(s, kind, *owner, actor)
	}
	if err != nil {
		s.logEvent(slog.LevelWarn, "owner.active_record_failed", eventData{Actor: actor, Err: err})
	}
}

func writeOwnerRecord(s Store, kind string, owner model.ProcessRef, actor string) error {
	dir := filepath.Join(s.dir, ownerRecordsDir)
	if err := privateDir(dir); err != nil {
		return err
	}
	trimOwnerRecords(dir)
	encoded, err := json.Marshal(ownerRecord{Active: actor, At: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(ownerRecordPath(s.dir, kind, owner), append(encoded, '\n'))
}

// IsActiveChat reports whether actor is the chat on screen in its owner
// process. A chat without an owner or without a record is not known to be on
// screen, so it reports false.
func (s Store) IsActiveChat(actor string) bool {
	var v model.Session
	if err := s.readLocked(func() (err error) { v, err = s.session(actor); return err }); err != nil || v.Owner == nil {
		return false
	}
	raw, err := statefile.ReadBytes(ownerRecordPath(s.dir, v.Kind, *v.Owner), ownerRecordLimit)
	var record ownerRecord
	return err == nil && statefile.DecodeStrictRecordJSON(raw, &record) == nil && record.Active == actor
}

// trimOwnerRecords keeps room for one more record under the cap, oldest first.
func trimOwnerRecords(dir string) { trimRecords(dir, time.Now(), 365*24*time.Hour, maxOwnerRecords) }

// deleteStaleOwnerRecords removes the owner records that no live owner process
// has. The file name keeps the process id and a hash of its start time, so the
// record of a process that exited stays distinct from one that reuses its id.
func deleteStaleOwnerRecords(s Store, sessions []model.Session) {
	dir := filepath.Join(s.dir, ownerRecordsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	live := map[string]bool{}
	for _, v := range sessions {
		if v.Owner != nil && processLiveness(v.Owner) != model.LivenessExited {
			live[filepath.Base(ownerRecordPath(s.dir, v.Kind, *v.Owner))] = true
		}
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") && !live[entry.Name()] {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}
