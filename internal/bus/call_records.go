package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A client's own hook sees the id of a tool call before the call runs. It
// writes a short-lived record for that id; the MCP server reads the record once
// when the call arrives. So the calling session is known without a secret that
// the model has to copy.
const (
	callsDir = "calls"
	callTTL  = 2 * time.Minute
	// callClockSlack is how much older than callTTL a record file may be before it is
	// refused or trimmed. The file time comes from the kernel, and on some systems (Linux)
	// that is a coarse clock that can be some milliseconds behind time.Now(), which the
	// writer used for expires_at. The slack is a few seconds, so a brand-new record is never
	// refused for that, and it stretches no record's life by more than this.
	callClockSlack = 5 * time.Second
	maxCallFiles   = 64
	// maxCallIDBytes bounds a host's call id.
	maxCallIDBytes = 256
	callRecordSize = 4 * 1024
)

// callRecord is what a hook leaves for one call. It has no schema field.
type callRecord struct {
	Actor      string `json:"actor"`
	Generation string `json:"generation"`
	ExpiresAt  string `json:"expires_at"`
	// Subagent marks a call made inside a subagent of the chat. The record
	// lives for one call, so this field needs no migration.
	Subagent bool `json:"subagent,omitempty"`
}

func callPath(dir, callID string) string {
	sum := sha256.Sum256([]byte(callID))
	return filepath.Join(dir, callsDir, hex.EncodeToString(sum[:16])+".json")
}

func validCallID(id string) bool {
	return id != "" && len(id) <= maxCallIDBytes && !strings.ContainsFunc(id, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// trimCalls removes expired records and keeps room for one more under the cap.
// The oldest records go first. Errors are ignored: a record that stays is read
// and refused when it is old.
func trimCalls(dir string, now time.Time, ttl time.Duration) {
	trimRecords(dir, now, ttl, maxCallFiles)
}

// trimRecords is trimCalls for any record folder: records older than ttl go,
// then the oldest go until fewer than limit remain.
func trimRecords(dir string, now time.Time, ttl time.Duration, limit int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type aged struct {
		path string
		mod  time.Time
	}
	var kept []aged
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		stale := now.Sub(info.ModTime()) > ttl+callClockSlack
		if stale {
			_ = os.Remove(path)
			continue
		}
		// A temporary file of a write and a record that is being read are not
		// records: they are never counted and never removed while they are fresh.
		if strings.HasSuffix(entry.Name(), ".json") {
			kept = append(kept, aged{path, info.ModTime()})
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].mod.Before(kept[j].mod) })
	for len(kept) >= limit {
		_ = os.Remove(kept[0].path)
		kept = kept[1:]
	}
}

const noCallRecordText = "Zalki cannot tell which chat this call is from: the client hook left no record for it"

var errNoCallRecord = model.NewError(model.CodeUnauthorized, "%s", noCallRecordText)

// Why takeRecord found no usable record. The caller words its own message.
var (
	errRecordMissing = errors.New("no record")
	errRecordExpired = errors.New("record expired")
)

// takeCall reads the record of a call and removes it in the same step, so a
// second call with the same id finds nothing.
func (c callIdentity) takeCall(callID string, ttl time.Duration) (callRecord, error) {
	if !validCallID(callID) {
		return callRecord{}, errNoCallRecord
	}
	record, err := takeRecord(callPath(c.store.dir, callID), ttl, func(r callRecord) string { return r.ExpiresAt })
	switch {
	case errors.Is(err, errRecordExpired):
		return callRecord{}, model.NewError(model.CodeUnauthorized, "the hook record for this call has expired; call the tool again")
	case err != nil:
		return callRecord{}, errNoCallRecord
	}
	return record, nil
}

// takeRecord moves the record at path away and reads it, so one reader gets it.
// expiresAt names the record's own expiry. The file's own age caps the
// lifetime: a record never lives longer than ttl after it was written, whatever
// its expiry says.
func takeRecord[T any](path string, ttl time.Duration, expiresAt func(T) string) (T, error) {
	var record, none T
	taken := path + ".taken-" + newID()
	if err := os.Rename(path, taken); err != nil {
		return none, errRecordMissing
	}
	defer os.Remove(taken) //nolint:errcheck // The record is spent either way.
	info, err := os.Stat(taken)
	if err != nil {
		return none, errRecordMissing
	}
	raw, err := statefile.ReadBytes(taken, callRecordSize)
	if err != nil || statefile.DecodeStrictRecordJSON(raw, &record) != nil {
		return none, errRecordMissing
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresAt(record))
	if err != nil {
		return none, errRecordMissing
	}
	if callRecordExpired(expires, info.ModTime(), time.Now(), ttl) {
		return none, errRecordExpired
	}
	return record, nil
}

// callRecordExpired says whether a record is too old to be used. ttl is the lifetime of the
// kind of record (callTTL for a call). Three limits, none of which compares the file time with
// the clock of the writer:
//   - expires_at must not be more than ttl ahead of now: a real record was written at most ttl
//     ago and expires ttl after it was written, so a record that claims more is not one a hook
//     wrote;
//   - the file must not be older than ttl plus callClockSlack, whatever expires_at says, so no
//     record lives longer than that after it was written;
//   - expires_at must be later than now.
func callRecordExpired(expires, modTime, now time.Time, ttl time.Duration) bool {
	return expires.After(now.Add(ttl)) || now.Sub(modTime) > ttl+callClockSlack || !now.Before(expires)
}
