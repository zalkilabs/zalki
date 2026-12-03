package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
)

// markClaimed rewrites the record of a chat as if its key had been claimed once and a second claim
// had been refused, and returns what a start must not change.
func markClaimed(t *testing.T, store bus.Store, id string) (generation, keyHash string) {
	t.Helper()
	path := filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(id, ":", "_")+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["adapter_state"] = json.RawMessage(`{"identity":"issued","refused":2}`)
	record["key_hash"] = json.RawMessage(`"` + strings.Repeat("ab", 32) + `"`)
	if raw, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	session := adapterTestSession(t, store, id)
	return session.Generation, session.KeyHash
}

// A start for a chat that is already registered, from anyone who knows the public chat id, changes
// nothing of the chat: not its generation, its credential or its claim state. Every source is the same.
func TestASecondStartOfARegisteredChatChangesNothingOfIt(t *testing.T) {
	for _, source := range []string{"new", "load", ""} {
		grokHome(t, grokChat)
		store := grokTestStore(t)
		if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
			t.Fatal(err)
		}
		id := "grok:" + grokChat
		generation, keyHash := markClaimed(t, store, id)
		if _, err := grokHook(t, store, "SessionStart", source); err != nil {
			t.Fatalf("source %q: %v", source, err)
		}
		after := adapterTestSession(t, store, id)
		if after.Generation != generation || after.KeyHash != keyHash || string(after.AdapterState) != `{"identity":"issued","refused":2}` || after.Retired {
			t.Fatalf("source %q: a second start changed the chat: generation %q->%q, key kept %v, state %s", source, generation, after.Generation, after.KeyHash == keyHash, after.AdapterState)
		}
		if after.Owner == nil || after.Owner.PID != os.Getpid() {
			t.Fatalf("source %q: the owner is not the listed process: %+v", source, after.Owner)
		}
	}
}

// grokStart sends a start of the chat with a working directory and a title of the caller's choice.
func grokStart(t *testing.T, store bus.Store, source, cwd, title string) {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "sessionstart")
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": grokChat, "cwd": cwd, "source": source, "session_title": title})
	if err := (&bus.Service{Store: store}).Hook(t.Context(), "grok", bytes.NewReader(raw), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

// A second start must not rename a chat or move its working directory: both show in the list of agents,
// and a start can come from anyone who knows the public chat id.
func TestASecondStartDoesNotRenameAChatOrMoveItsDirectory(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	grokStart(t, store, "new", "/workspace", "first name")
	id := "grok:" + grokChat
	first := adapterTestSession(t, store, id)
	if first.Name != "first name" || first.CWD != "/workspace" {
		t.Fatalf("the first start: %q %q", first.Name, first.CWD)
	}
	for _, source := range []string{"new", "load"} {
		grokStart(t, store, source, "/elsewhere", "another name")
		after := adapterTestSession(t, store, id)
		if after.Name != "first name" || after.CWD != "/workspace" || after.Generation != first.Generation {
			t.Fatalf("source %q: name %q, directory %q, generation kept %v", source, after.Name, after.CWD, after.Generation == first.Generation)
		}
	}
}

// A chat that has ended and starts again is registered anew: a new generation, a new credential that was
// never handed out, and an unclaimed state.
func TestAChatThatEndedIsRegisteredAnewAtItsNextStart(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
		t.Fatal(err)
	}
	id := "grok:" + grokChat
	generation, keyHash := markClaimed(t, store, id)
	if _, err := grokHook(t, store, "SessionEnd", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := grokHook(t, store, "SessionStart", "load"); err != nil {
		t.Fatal(err)
	}
	after := adapterTestSession(t, store, id)
	if after.Retired || after.Generation == generation || after.KeyHash == keyHash || string(after.AdapterState) != `{"identity":"unclaimed"}` {
		t.Fatalf("a chat that ended was not registered anew: %+v", after)
	}
}
