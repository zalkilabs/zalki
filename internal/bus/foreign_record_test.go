package bus

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/platform"
)

// existingStore is a store whose state folder is already there, as on a machine that uses Zalki.
func existingStore(t *testing.T) Store {
	t.Helper()
	store := fixtureStore(t)
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return store
}

func foreignFile(t *testing.T, store Store) string {
	t.Helper()
	path, ok := foreignRecordPath(store, "claude")
	if !ok {
		t.Fatal("no path")
	}
	return path
}

// A refused call is counted by event word and check word, with the first and the last time.
func TestARefusedCallIsCountedByWordsAndTimes(t *testing.T) {
	store := existingStore(t)
	first := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	store.recordForeign("claude", "SessionStart", []string{"env", "transcript_path"}, first)
	store.recordForeign("claude", "PostToolUse", []string{"env"}, first.Add(time.Hour))
	store.recordForeign("claude", "PostToolUse", []string{"env"}, first.Add(30*time.Minute)) // out of order: last stays the latest
	store.recordForeign("claude", "Stop", nil, first.Add(-2*time.Hour))                      // earlier than the first: first moves back
	got := store.ForeignHooks()
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	g := got[0]
	if g.Kind != "claude" || g.Count != 4 || g.First != "2026-12-03T08:00:00Z" || g.Last != "2026-12-03T11:00:00Z" {
		t.Fatalf("%+v", g)
	}
	if g.Events["SessionStart"] != 1 || g.Events["PostToolUse"] != 2 || g.Events["Stop"] != 1 || len(g.Events) != 3 || g.Checks["env"] != 3 || g.Checks["transcript_path"] != 1 || len(g.Checks) != 2 {
		t.Fatalf("%+v", g)
	}
	if g.Label == "" || g.Label == "claude" {
		t.Fatalf("the label comes from the adapter: %q", g.Label)
	}
}

// Only the fixed words are written; nothing the foreign client sent can get into the file.
func TestOnlyFixedWordsAreWrittenAndNothingElse(t *testing.T) {
	store := existingStore(t)
	store.recordForeign("claude", "SessionStart", []string{"x::set-output name=a::b", "env", "/fixture/secret", "TRANSCRIPT_PATH"}, time.Now())
	raw, err := os.ReadFile(foreignFile(t, store))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "set-output") || strings.Contains(text, "secret") || strings.Contains(text, "TRANSCRIPT") || len(raw) > 512 {
		t.Fatalf("%d bytes: %s", len(raw), text)
	}
	if strings.Contains(text, "schema") {
		t.Fatalf("a new record has no schema field: %s", text)
	}
	// A kind that is not an adapter kind name writes no file.
	store.recordForeign("../claude", "Stop", []string{"env"}, time.Now())
	store.recordForeign("", "Stop", []string{"env"}, time.Now())
	entries, _ := os.ReadDir(filepath.Join(store.dir, foreignDir))
	for _, entry := range entries {
		if entry.Name() != "claude.json" && entry.Name() != "claude.lock" {
			t.Fatalf("unexpected file %s", entry.Name())
		}
	}
}

// A place without Zalki state is not created by a refused call.
func TestARefusedCallNeverCreatesTheStateFolder(t *testing.T) {
	store := fixtureStore(t)
	store.dir = filepath.Join(t.TempDir(), "no-state-here")
	store.recordForeign("claude", "SessionStart", []string{"env"}, time.Now())
	if _, err := os.Stat(store.dir); !os.IsNotExist(err) {
		t.Fatalf("the state folder was created: %v", err)
	}
	if got := store.ForeignHooks(); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

// lockedBuffer is a log sink that many goroutines can write to.
type lockedBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}

// loggingStore is an existing store that logs to a buffer.
func loggingStore(t *testing.T) (Store, *lockedBuffer) {
	t.Helper()
	store := existingStore(t)
	sink := &lockedBuffer{}
	store.logger = slog.New(slog.NewJSONHandler(sink, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return store, sink
}

// droppedWrites counts the Warn lines of writes that gave up, and fails when a Warn line says anything else.
func droppedWrites(t *testing.T, sink *lockedBuffer) int {
	t.Helper()
	var dropped int
	for _, line := range strings.Split(strings.TrimSpace(sink.String()), "\n") {
		if line == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if row["msg"] == "foreign.record_unavailable" {
			if row["level"] != "WARN" {
				t.Fatalf("level %v: %s", row["level"], line)
			}
			dropped++
		}
	}
	return dropped
}

// holdRecordLock takes the record lock of a kind on a descriptor of its own, as another process would
// (a lock is per open file, so it also blocks a call of this process), and returns the release.
func holdRecordLock(t *testing.T, store Store, kind string) (release func()) {
	t.Helper()
	dir := filepath.Join(store.dir, foreignDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := platform.OpenLockFile(filepath.Join(dir, kind+".lock"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.LockExclusive(fd, true); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := platform.CloseLockFile(fd); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// quickGiveUp is a wait so short that a held lock makes the write give up at once, with no sleep.
var quickGiveUp = foreignWait{limit: 0, pause: time.Nanosecond}

// The count is a lower bound. Many refused calls at the same moment each either add one to the
// count or are dropped with one Warn line, so count + dropped is always the number of calls.
// (The test does not say how many are dropped: that depends on how busy the machine is.)
func TestConcurrentRefusedCallsAreEitherCountedOrLoggedAsDropped(t *testing.T) {
	store, sink := loggingStore(t)
	var wg sync.WaitGroup
	const n = 40
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store.recordForeign("claude", "PostToolUse", []string{"env"}, time.Now())
		}()
	}
	wg.Wait()
	got := store.ForeignHooks()
	counted := 0
	if len(got) == 1 {
		counted = got[0].Count
	}
	if dropped := droppedWrites(t, sink); counted+dropped != n {
		t.Fatalf("counted %d + dropped %d is not %d calls: %+v", counted, dropped, n, got)
	}
}

// With the lock held by another program, a refused call is dropped: nothing is written, the
// count stays, exactly one Warn line is logged, and the caller gets nothing to handle.
func TestADroppedWriteLeavesTheCountAndLogsOneWarning(t *testing.T) {
	store, sink := loggingStore(t)
	store.recordForeign("claude", "SessionStart", []string{"env"}, time.Now())
	store.recordForeign("claude", "PostToolUse", []string{"env"}, time.Now())
	before, err := os.ReadFile(foreignFile(t, store))
	if err != nil {
		t.Fatal(err)
	}
	release := holdRecordLock(t, store, "claude")
	store.recordForeignWithin("claude", "Stop", []string{"transcript_path"}, time.Now(), quickGiveUp)
	if dropped := droppedWrites(t, sink); dropped != 1 {
		t.Fatalf("%d warnings: %s", dropped, sink.String())
	}
	after, err := os.ReadFile(foreignFile(t, store))
	if err != nil || string(after) != string(before) {
		t.Fatalf("the record changed while the lock was held: %v\n%s\n%s", err, before, after)
	}
	if got := store.ForeignHooks(); len(got) != 1 || got[0].Count != 2 {
		t.Fatalf("%+v", got)
	}
	release()
	store.recordForeign("claude", "Stop", nil, time.Now())
	if got := store.ForeignHooks(); len(got) != 1 || got[0].Count != 3 {
		t.Fatalf("a call after the release must count: %+v", got)
	}
	if dropped := droppedWrites(t, sink); dropped != 1 {
		t.Fatalf("%d warnings after the release: %s", dropped, sink.String())
	}
}

// This is the cause of "counted 39 of 40" that a full test run showed under load: one call
// waited longer than the budget for the lock, was dropped and logged, and the other 39 were
// counted. Here the same thing is made to happen on purpose and without a clock.
func TestOneDroppedWriteLeavesTheCountOneShort(t *testing.T) {
	store, sink := loggingStore(t)
	release := holdRecordLock(t, store, "claude")
	store.recordForeignWithin("claude", "PostToolUse", []string{"env"}, time.Now(), quickGiveUp)
	release()
	const rest = 39
	for i := 0; i < rest; i++ { // one after the other: the lock is free, so none of them waits
		store.recordForeign("claude", "PostToolUse", []string{"env"}, time.Now())
	}
	got := store.ForeignHooks()
	if dropped := droppedWrites(t, sink); dropped != 1 || len(got) != 1 || got[0].Count != rest {
		t.Fatalf("want 39 counted and 1 dropped of 40 calls; dropped %d: %+v", dropped, got)
	}
}

// A call waits at most about 50 ms for the lock: a hook of a client must not wait long for another program.
func TestTheWaitForTheRecordLockIsAboutFiftyMilliseconds(t *testing.T) {
	if w := defaultForeignWait(); w.limit != 50*time.Millisecond || w.pause != time.Millisecond {
		t.Fatalf("%+v", w)
	}
}

// A damaged or hand-edited file never breaks anything and shows no text it should not.
func TestADamagedRecordIsSkippedOrCleaned(t *testing.T) {
	store := existingStore(t)
	dir := filepath.Join(store.dir, foreignDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("claude.json", `{"first":1,"last":2,"count":3,"events":{"Stop":2,"x\ny":1,"`+strings.Repeat("a", 40)+`":1},"checks":{"env":1,"secret_word":9}}`)
	write("codex.json", `not json`)
	write("cursor.json", `{"count":0}`)
	write("bad kind.json", `{"count":5,"last":9}`)
	write("notes.txt", `{"count":5}`)
	if err := os.Mkdir(filepath.Join(dir, "gemini.json"), 0o700); err != nil { // a folder with a record's name
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "claude.json"), filepath.Join(dir, "opencode.json")); err != nil { // a link to a good record
		t.Fatal(err)
	}
	got := store.ForeignHooks()
	if len(got) != 1 || got[0].Kind != "claude" {
		t.Fatalf("%+v", got)
	}
	if got[0].Events["Stop"] != 2 || len(got[0].Events) != 1 || got[0].Checks["env"] != 1 || len(got[0].Checks) != 1 {
		t.Fatalf("only plain words of the fixed sets may show: %+v", got[0])
	}
	// Writing again over a damaged file starts it again and still succeeds.
	store.recordForeign("codex", "Stop", []string{"env"}, time.Now())
	for _, rec := range store.ForeignHooks() {
		if rec.Kind == "codex" && rec.Count != 1 {
			t.Fatalf("%+v", rec)
		}
	}
}

// The words of one file are bounded.
func TestTheWordsOfOneRecordAreBounded(t *testing.T) {
	var r foreignRecord
	for i := 0; i < 100; i++ {
		r.add(strings.Repeat("a", i%30+1)+string(rune('a'+i%26)), nil, time.Now())
	}
	if len(r.Events) > maxForeignWords || r.Count != 100 {
		t.Fatalf("%d words, count %d", len(r.Events), r.Count)
	}
}

// A failing write is only logged: the caller sees nothing.
func TestAFailingRecordWriteIsNotAnError(t *testing.T) {
	store := existingStore(t)
	if err := os.WriteFile(filepath.Join(store.dir, foreignDir), []byte("a file, not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.recordForeign("claude", "SessionStart", []string{"env"}, time.Now()) // must not panic or block
}

// The folder of the records is private to the user, like the state folder.
func TestTheForeignHooksFolderIsPrivate(t *testing.T) {
	store := existingStore(t)
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	info, err := os.Stat(filepath.Join(store.dir, foreignDir))
	if err != nil || !info.IsDir() {
		t.Fatalf("no folder: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("the folder mode is %o, want 700", mode)
	}
}

// The record file is private (0600) and is replaced by a rename of a temporary file: the file
// after a second call is another file (another inode), and no temporary file stays.
func TestTheRecordFileIsPrivateAndWrittenByRename(t *testing.T) {
	store := existingStore(t)
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	path := foreignFile(t, store)
	first, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	second, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := second.Mode().Perm(); mode != 0o600 {
		t.Fatalf("the record mode is %o, want 600", mode)
	}
	if os.SameFile(first, second) {
		t.Fatal("the record was changed in place: it must be written to a temporary file and renamed over the old one")
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, foreignDir))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".foreign-") {
			t.Fatalf("a temporary file stayed: %s", entry.Name())
		}
	}
}

// A record that is damaged but partly readable is not trusted: doctor does not show it, and the next
// refused call starts a new record (one call), logged as a reset.
func TestAPartlyReadableDamagedRecordIsResetAndNotTrusted(t *testing.T) {
	for name, damaged := range map[string]string{
		"cut off":          `{"first":1000,"last":2000,"count":7,"events":{"Stop":7},"checks":{"env":7}`,
		"trailing garbage": `{"first":1000,"last":2000,"count":7,"events":{"Stop":7},"checks":{"env":7}}` + "\n{",
		"wrong type":       `{"first":1000,"last":2000,"count":"seven","events":{"Stop":7},"checks":{"env":7}}`,
	} {
		store, sink := loggingStore(t)
		if err := os.MkdirAll(filepath.Join(store.dir, foreignDir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(foreignFile(t, store), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := store.ForeignHooks(); len(got) != 0 {
			t.Fatalf("%s: a damaged record was shown: %+v", name, got)
		}
		store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
		got := store.ForeignHooks()
		if len(got) != 1 || got[0].Count != 1 {
			t.Fatalf("%s: the damaged record was trusted: %+v", name, got)
		}
		if !strings.Contains(sink.String(), "foreign.record_reset") {
			t.Fatalf("%s: the reset was not logged: %s", name, sink.String())
		}
	}
}

// A count edited by hand to the largest number does not wrap: it stays at the cap, a new call
// does not make it negative, and doctor still shows the record.
func TestACountAtTheCapNeverWrapsAndTheRecordStaysVisible(t *testing.T) {
	store := existingStore(t)
	writeForeignRecord(t, store, `{"first":1000,"last":2000,"count":9223372036854775807,"events":{"Stop":9223372036854775807},"checks":{"env":9223372036854775807}}`)
	got := store.ForeignHooks()
	if len(got) != 1 || !holdsTheCap(got[0].Count, got[0].Events, got[0].Checks) {
		t.Fatalf("a huge count is shown as the cap: %+v", got)
	}
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	got = store.ForeignHooks()
	if len(got) != 1 || !holdsTheCap(got[0].Count, got[0].Events, got[0].Checks) {
		t.Fatalf("a call at the cap wrapped or hid the record: %+v", got)
	}
	// The file itself holds the cap, not one more (the reader would hide the difference).
	raw, err := os.ReadFile(foreignFile(t, store))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk foreignRecord
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if !holdsTheCap(onDisk.Count, onDisk.Events, onDisk.Checks) {
		t.Fatalf("the record file holds more than the cap: %+v", onDisk)
	}
	writeForeignRecord(t, store, `{"first":1000,"last":2000,"count":999999999,"events":{"Stop":999999999},"checks":{"env":999999999}}`)
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	if got = store.ForeignHooks(); len(got) != 1 || got[0].Count != maxForeignCount {
		t.Fatalf("one below the cap, two calls: %+v", got)
	}
}

// writeForeignRecord puts a record file of one line in the state folder of the store.
func writeForeignRecord(t *testing.T, store Store, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(store.dir, foreignDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(foreignFile(t, store), []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// holdsTheCap says whether the count, the Stop count and the env count are all at the cap.
func holdsTheCap(count int, events, checks map[string]int) bool {
	return count == maxForeignCount && events["Stop"] == maxForeignCount && checks["env"] == maxForeignCount
}

// Every check word that the log allows (the fixed set, which a later change may extend: today it
// holds "env", "transcript_path", "session" and "not_listed") is recorded and read back.
func TestEveryCheckWordOfTheFixedSetIsRecordedAndReadBack(t *testing.T) {
	store := existingStore(t)
	words := make([]string, 0, len(foreignChecks))
	for word := range foreignChecks {
		words = append(words, word)
	}
	slices.Sort(words)
	store.recordForeign("claude", "Stop", words, time.Now())
	got := store.ForeignHooks()
	if len(got) != 1 || len(got[0].Checks) != len(words) {
		t.Fatalf("%d words in the set, record: %+v", len(words), got)
	}
	for _, word := range words {
		if got[0].Checks[word] != 1 {
			t.Errorf("check word %q was not recorded", word)
		}
	}
}

// A record edited by hand to a negative count is not shown, and the next refused call starts the
// count again from one (it is never added to a negative number).
func TestANegativeCountIsHiddenAndStartsAgain(t *testing.T) {
	store := existingStore(t)
	if err := os.MkdirAll(filepath.Join(store.dir, foreignDir), 0o700); err != nil {
		t.Fatal(err)
	}
	negative := `{"first":1000,"last":2000,"count":-5,"events":{"Stop":-5},"checks":{"env":-5}}` + "\n"
	if err := os.WriteFile(foreignFile(t, store), []byte(negative), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := store.ForeignHooks(); len(got) != 0 {
		t.Fatalf("a negative count was shown: %+v", got)
	}
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	if got := store.ForeignHooks(); len(got) != 1 || got[0].Count != 1 || got[0].Events["Stop"] != 1 || got[0].Checks["env"] != 1 {
		t.Fatalf("the count did not start again from one: %+v", got)
	}
}

// The record is written only where the store would use the state folder: a state folder that is a
// link, or is not private, gets nothing written, and the refused call logs one Warn line.
func TestARefusedCallWritesNothingIntoALinkedStateFolder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, link := filepath.Join(root, "target"), filepath.Join(root, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	store, sink := loggingStore(t)
	store.dir = link
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("the link target holds %d entries (%v), want none", len(entries), err)
	}
	if got := droppedWrites(t, sink); got != 1 {
		t.Fatalf("%d Warn lines, want one", got)
	}
}

// A state folder that does not exist is not created and says nothing: this is the quiet case of
// a refused call on a machine that has no state yet.
func TestARefusedCallWithoutAStateFolderCreatesNothingAndLogsNothing(t *testing.T) {
	store, sink := loggingStore(t)
	if err := os.RemoveAll(store.dir); err != nil {
		t.Fatal(err)
	}
	store.recordForeign("claude", "Stop", []string{"env"}, time.Now())
	if _, err := os.Stat(store.dir); !os.IsNotExist(err) {
		t.Fatalf("the state folder was created (%v)", err)
	}
	if got := droppedWrites(t, sink); got != 0 {
		t.Fatalf("%d Warn lines, want none", got)
	}
}
