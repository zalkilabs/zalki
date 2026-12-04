package bus

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A refused hook call (a program that is not the adapter's client runs its hooks)
// is counted in one small file per adapter kind, so that the user can find out
// that it happened: STATE/foreign-hooks/<kind>.json. The count is "at least": a write that
// cannot get the lock in time is dropped and logged (see foreignLockRetries). The file holds numbers, two
// times and fixed words only: no session ID, no path, no environment value, no
// text of the input. Core never reads it to decide anything; doctor shows it.
// Nothing existing changes: a Zalki that does not know the folder ignores it.
const (
	foreignDir      = "foreign-hooks"
	maxForeignFile  = 4 << 10
	maxForeignWords = 16 // distinct event words or check words in one file
	// maxForeignCount is the largest count a record holds. A count never wraps: at this number
	// it stays, and a record edited by hand to a larger number is read as this number.
	maxForeignCount = 1_000_000_000
)

// A refused call waits for the record's own lock for foreignLockLimit at most, 50 ms (a write
// takes about half a millisecond; a hook must not wait long for a foreign program). Then it
// gives up: the write is dropped, one Warn line foreign.record_unavailable is logged, and the
// call stays a success. So the count in the record is a lower bound: it is never too high,
// and it can be too low when many refused calls arrive at the same moment. The wait is a
// parameter of the writer, so tests can shorten it; production code always passes
// defaultForeignWait.
const (
	foreignLockLimit = 50 * time.Millisecond
	foreignLockPause = time.Millisecond
)

// foreignWait is how long a write waits for the record lock: it tries again after each pause
// until the limit has passed. A limit of zero tries once.
type foreignWait struct {
	limit time.Duration
	pause time.Duration
}

func defaultForeignWait() foreignWait {
	return foreignWait{limit: foreignLockLimit, pause: foreignLockPause}
}

type foreignRecord struct {
	First  int64          `json:"first"`
	Last   int64          `json:"last"`
	Count  int            `json:"count"`
	Events map[string]int `json:"events"`
	Checks map[string]int `json:"checks"`
}

// ForeignHooks is what doctor shows of one adapter kind's record.
type ForeignHooks struct {
	Kind   string         `json:"kind"`
	Label  string         `json:"label"`
	Count  int            `json:"count"`
	First  string         `json:"first"`
	Last   string         `json:"last"`
	Events map[string]int `json:"events"`
	Checks map[string]int `json:"checks"`
}

func foreignRecordPath(s Store, kind string) (string, bool) {
	if !model.ValidKind(kind) {
		return "", false
	}
	return filepath.Join(s.dir, foreignDir, kind+".json"), true
}

// recordForeign counts one refused call. event is the adapter's event word (a word of its
// descriptor, or "unknown"); checks are the failed check words. It never creates the state
// folder (a refusal in a place without Zalki state leaves nothing behind), uses its own small
// lock and not the journal lock (which runs recovery), and never fails the hook: a problem is
// logged and the call stays a success.
func (s Store) recordForeign(kind, event string, checks []string, now time.Time) {
	s.recordForeignWithin(kind, event, checks, now, defaultForeignWait())
}

// recordForeignWithin is recordForeign with the wait for the lock given.
func (s Store) recordForeignWithin(kind, event string, checks []string, now time.Time, wait foreignWait) {
	path, ok := foreignRecordPath(s, kind)
	if !ok {
		return
	}
	// The record is written only where the state folder already exists, and only where the store
	// itself would use it: a state folder that is a link, or is not private, gets nothing written.
	if err := fsutil.CheckPrivateStateDir(s.dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logEvent(slog.LevelWarn, "foreign.record_unavailable", eventData{Agent: kind, Err: err})
		}
		return
	}
	if err := s.writeForeign(path, kind, event, checks, now, wait); err != nil {
		s.logEvent(slog.LevelWarn, "foreign.record_unavailable", eventData{Agent: kind, Err: err})
	}
}

func (s Store) writeForeign(path, kind, event string, checks []string, now time.Time, wait foreignWait) error {
	dir := filepath.Dir(path)
	if err := privateDir(dir); err != nil {
		return err
	}
	fd, err := platform.OpenLockFile(filepath.Join(dir, kind+".lock"), true)
	if err != nil {
		return err
	}
	defer platform.CloseLockFile(fd) //nolint:errcheck // Closing also releases the lock.
	started := time.Now()
	for {
		err = platform.LockExclusive(fd, true)
		if err == nil {
			break
		}
		if !platform.LockBusy(err) || time.Since(started) >= wait.limit {
			return err
		}
		time.Sleep(wait.pause)
	}
	defer platform.Unlock(fd) //nolint:errcheck // Descriptor close also releases the lock.
	var record foreignRecord
	if err := statefile.ReadJSON(path, maxForeignFile, &record); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logEvent(slog.LevelWarn, "foreign.record_reset", eventData{Agent: kind, Err: err})
		record = foreignRecord{}
	}
	record.add(event, checks, now)
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return replaceWithoutSync(path, append(encoded, '\n'))
}

// replaceWithoutSync writes a file by a temporary file and a rename, so a reader never sees a
// half-written record, but it does not wait for the disk (no fsync). The record is a counter
// for doctor: after a power failure it may be a few counts behind, and a damaged file is
// started again. The wait for the disk was about 10 ms per refused call.
func replaceWithoutSync(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".foreign-")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// clampCount keeps a count from a file inside 0 to maxForeignCount: a record edited by hand
// cannot make a count negative or so large that adding one wraps it.
func clampCount(n int) int {
	return min(max(n, 0), maxForeignCount)
}

// bumpedCount is n plus one, never above maxForeignCount.
func bumpedCount(n int) int {
	return min(clampCount(n)+1, maxForeignCount)
}

// add counts one call. Words outside the fixed sets are not written.
func (r *foreignRecord) add(event string, checks []string, now time.Time) {
	at := now.UnixMilli()
	if r.First == 0 || at < r.First {
		r.First = at
	}
	if at > r.Last {
		r.Last = at
	}
	r.Count = bumpedCount(r.Count)
	if r.Events == nil {
		r.Events = map[string]int{}
	}
	if r.Checks == nil {
		r.Checks = map[string]int{}
	}
	if _, seen := r.Events[event]; seen || len(r.Events) < maxForeignWords {
		r.Events[event] = bumpedCount(r.Events[event])
	}
	for _, name := range checks {
		if !foreignChecks[name] {
			continue
		}
		if _, seen := r.Checks[name]; seen || len(r.Checks) < maxForeignWords {
			r.Checks[name] = bumpedCount(r.Checks[name])
		}
	}
}

// ForeignHooks lists the records of refused calls, one per adapter kind, for doctor. A
// missing folder, an unreadable file or a name that is not an adapter kind is skipped.
func (s Store) ForeignHooks() []ForeignHooks {
	out := []ForeignHooks{}
	entries, err := os.ReadDir(filepath.Join(s.dir, foreignDir))
	if err != nil {
		return out
	}
	for _, entry := range entries {
		kind, isRecord := strings.CutSuffix(entry.Name(), ".json")
		path, ok := foreignRecordPath(s, kind)
		if !isRecord || !ok || !entry.Type().IsRegular() {
			continue
		}
		var record foreignRecord
		if statefile.ReadJSON(path, maxForeignFile, &record) != nil || record.Count <= 0 {
			continue
		}
		label := kind
		if adapter, err := s.registry.Lookup(kind); err == nil {
			label = adapter.Descriptor().Label
		}
		out = append(out, ForeignHooks{Kind: kind, Label: label, Count: clampCount(record.Count),
			First: time.UnixMilli(record.First).UTC().Format(time.RFC3339), Last: time.UnixMilli(record.Last).UTC().Format(time.RFC3339),
			Events: knownWords(record.Events, nil), Checks: knownWords(record.Checks, foreignChecks)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// knownWords copies the counts; with a set, only words of the set (a file edited by hand
// cannot put other text into doctor), and at most maxForeignWords of them.
func knownWords(counts map[string]int, set map[string]bool) map[string]int {
	out := map[string]int{}
	words := make([]string, 0, len(counts))
	for word := range counts {
		words = append(words, word)
	}
	slices.Sort(words)
	for _, word := range words {
		if len(out) >= maxForeignWords || counts[word] <= 0 || !plainWord(word) || (set != nil && !set[word]) {
			continue
		}
		out[word] = clampCount(counts[word])
	}
	return out
}

// plainWord is a short word of letters, digits and underscores.
func plainWord(word string) bool {
	if word == "" || len(word) > 32 {
		return false
	}
	for _, r := range word {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}
