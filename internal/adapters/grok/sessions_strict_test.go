package grok

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The client's list is read strictly: one row that does not have the known shape makes the whole list
// unknown, even next to a good row of the chat itself. "Liveness unknown" never lists a chat.
func TestOneBadRowBesideAGoodRowListsNoChat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active_sessions.json")
	for name, bad := range map[string]string{
		"a pid that is a string":       `{"session_id":"other","pid":"5"}`,
		"an id that is a number":       `{"session_id":5,"pid":1}`,
		"a row that is not an object":  `"other"`,
		"a pid that is a float string": `{"session_id":"other","pid":"1.5"}`,
	} {
		content := fmt.Sprintf(`[{"session_id":%q,"pid":%d},%s]`, chatID, os.Getpid(), bad)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if openChat(dir, chatID) || ownerOf(dir, chatID) != nil {
			t.Fatalf("%s: a good row was trusted next to a bad one", name)
		}
	}
	good := fmt.Sprintf(`[{"session_id":"other","pid":%d},{"session_id":%q,"pid":%d}]`, os.Getpid(), chatID, os.Getpid())
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if !openChat(dir, chatID) || ownerOf(dir, chatID) == nil {
		t.Fatal("a good list with two rows did not list the chat")
	}
}
