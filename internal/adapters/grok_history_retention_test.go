package adapters_test

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestGrokHistoryRetentionRemovesOnlyTheDeletedRegistration(t *testing.T) {
	for _, bound := range []bool{true, false} {
		name := "newer registration"
		if bound {
			name = "matching registration"
		}
		t.Run(name, func(t *testing.T) { checkGrokRetention(t, bound) })
	}
}

func checkGrokRetention(t *testing.T, bound bool) {
	t.Helper()
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	if !bound {
		replaceHistory(t, b, "foreign binding")
	}
	path := historyFile(t, b)
	saved := readHistoryBytes(t, path)
	if _, err := b.store.Prune(false, []string{b.chat}); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		r, err := b.store.PruneRetired(dry, nil, 0)
		if err != nil || len(r.DeletedSessions) != 1 || r.DeletedSessions[0].ID != b.chat {
			t.Fatal("retention did not select the retired chat", err)
		}
		got, err := os.ReadFile(path)
		if bound && !dry {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retention left the deleted registration's history", err)
			}
		} else if err != nil || !bytes.Equal(got, saved) {
			t.Fatal("retention changed history outside its deletion", err)
		}
	}
}
