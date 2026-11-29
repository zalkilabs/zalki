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
	got := ambiguousList([]model.Session{
		{ID: "codex:a", CWD: "/work/api", UpdatedAt: at(10 * time.Second)},
		{ID: "claude:b", CWD: "/work/web", UpdatedAt: at(5 * time.Minute)},
		{ID: "codex:c", CWD: "/work/ops", UpdatedAt: at(3 * time.Hour)},
		{ID: "codex:d", CWD: "/work/old", UpdatedAt: at(72 * time.Hour)},
		{ID: "codex:e", CWD: "", UpdatedAt: "not a time"},
	}, now)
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
	got := ambiguousList(matches, now)
	if strings.Count(got, "folder /w") != maxAmbiguousListed || !strings.HasSuffix(got, "; and 3 more") {
		t.Fatalf("capped list: %q", got)
	}
	long := "/" + strings.Repeat("x", 300) + "\nforged line"
	text := folderText(long)
	if strings.ContainsAny(text, "\n\r") || len([]rune(text)) > 110 || !strings.Contains(text, "…") {
		t.Fatalf("folder text is not one short line: %q", text)
	}
}
