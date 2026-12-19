package bus

import (
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestAmbiguousListShowsIDFolderAndAge(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339Nano) }
	listed := []model.Session{
		{ID: "codex:a", CWD: "/work/api", UpdatedAt: at(10 * time.Second)},
		{ID: "claude:b", CWD: "/work/web", UpdatedAt: at(5 * time.Minute)},
		{ID: "codex:c", CWD: "/work/ops", UpdatedAt: at(3 * time.Hour)},
		{ID: "codex:d", CWD: "/work/old", UpdatedAt: at(72 * time.Hour)},
		{ID: "codex:e", CWD: "", UpdatedAt: "not a time"},
	}
	got := listText(listed, len(listed), now, nil)
	const want = "codex:a (folder /work/api, active now); claude:b (folder /work/web, active 5 min ago); codex:c (folder /work/ops, active 3 h ago); codex:d (folder /work/old, active 3 days ago); codex:e (folder unknown, last activity unknown)"
	if got != want {
		t.Fatalf("list:\n got %q\nwant %q", got, want)
	}
}

func TestAmbiguousListIsCappedAndPlain(t *testing.T) {
	now := time.Now()
	matches := make([]model.Session, 0, 11)
	for i := range 11 {
		matches = append(matches, model.Session{ID: "codex:" + string(rune('a'+i)), CWD: "/w", UpdatedAt: now.Format(time.RFC3339Nano)})
	}
	got := newAmbiguousName("x", matches, now).err.Error()
	if strings.Count(got, "folder /w") != maxAmbiguousListed || !strings.HasSuffix(got, "; and 3 more") || !strings.HasPrefix(got, "conflict: ambiguous session name \"x\"; use an exact ID: ") {
		t.Fatalf("capped list: %q", got)
	}
	long := "/" + strings.Repeat("x", 300) + "\nforged line"
	text := folderText(long)
	if strings.ContainsAny(text, "\n\r") || len([]rune(text)) > 110 || !strings.Contains(text, "…") {
		t.Fatalf("folder text is not one short line: %q", text)
	}
}

func TestEndedListNamesRetiredSessionsAndCapsThem(t *testing.T) {
	one := endedList([]model.Session{{ID: "codex:a"}})
	if one != "retired session codex:a" {
		t.Fatalf("one: %q", one)
	}
	many := make([]model.Session, 0, maxAmbiguousListed+2)
	for i := range maxAmbiguousListed + 2 {
		many = append(many, model.Session{ID: "codex:" + string(rune('a'+i))})
	}
	got := endedList(many)
	if !strings.HasPrefix(got, "retired sessions codex:a, codex:b") || !strings.HasSuffix(got, ", and 2 more") {
		t.Fatalf("many: %q", got)
	}
}

// A send by name to a session that has ended says so, with its ID; a name that
// never existed keeps the plain refusal, and a live session of that name wins.
func TestSendByNameToAnEndedSessionSaysItHasEnded(t *testing.T) {
	store := fixtureStore(t)
	gone, _ := register(t, store, "codex")
	gone.Name = "reviewer"
	gone.Retired, gone.State, gone.RetiredReason = true, model.StateRetired, "session_end"
	if err := store.locked(func() error { return store.saveSession(gone) }); err != nil {
		t.Fatal(err)
	}
	_, err := store.resolve("reviewer")
	want := `no registered session named "reviewer"; it has ended (retired session ` + gone.ID + `) and takes no messages; use list_agents for live sessions`
	if err == nil || err.Error() != "unavailable: "+want {
		t.Fatalf("an ended session: %v", err)
	}
	if _, err := store.resolve("claude:reviewer"); err == nil || strings.Contains(err.Error(), "has ended") {
		t.Fatalf("another kind: %v", err)
	}
	if _, err := store.resolve("nobody"); err == nil || strings.Contains(err.Error(), "has ended") || !strings.Contains(err.Error(), "use list_agents for names and exact IDs") {
		t.Fatalf("a name that never existed: %v", err)
	}
	live, _ := register(t, store, "codex")
	live.Name = "reviewer"
	if err := store.locked(func() error { return store.saveSession(live) }); err != nil {
		t.Fatal(err)
	}
	if got, err := store.resolve("reviewer"); err != nil || got.ID != live.ID {
		t.Fatalf("a live session of that name: %v %v", got.ID, err)
	}
}

// Only retired sessions count as ended: a live one with the name is not listed.
func TestEndedSessionsAreOnlyTheRetiredOnes(t *testing.T) {
	store := fixtureStore(t)
	gone, _ := register(t, store, "codex")
	gone.Name, gone.Retired, gone.State = "reviewer", true, model.StateRetired
	live, _ := register(t, store, "codex")
	live.Name = "reviewer"
	for _, v := range []model.Session{gone, live} {
		if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
			t.Fatal(err)
		}
	}
	ended := endedSessions(store, "reviewer", "")
	if len(ended) != 1 || ended[0].ID != gone.ID {
		t.Fatalf("ended sessions: %+v", ended)
	}
}
