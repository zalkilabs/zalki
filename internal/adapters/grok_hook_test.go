package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
)

// grokTestStore is a store whose registry holds the Grok Build adapter: the built-in registry does not
// hold it until the client is offered to users.
func grokTestStore(t *testing.T) bus.Store {
	t.Helper()
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

const grokChat = "9a262261-6957-4d4c-bfc5-15a1cb75f312"

// grokHome makes a client folder whose active_sessions.json lists the chats given (each with this
// test process as its running process).
func grokHome(t *testing.T, listed ...string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	rows := make([]map[string]any, 0, len(listed))
	for _, id := range listed {
		rows = append(rows, map[string]any{"session_id": id, "pid": os.Getpid(), "pid_start": 1, "cwd": "/workspace"})
	}
	raw, _ := json.Marshal(rows)
	if err := os.WriteFile(filepath.Join(dir, "active_sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func grokHook(t *testing.T, store bus.Store, event, source string) (string, error) {
	t.Helper()
	id := grokChat
	t.Setenv("GROK_SESSION_ID", id)
	t.Setenv("GROK_HOOK_EVENT", strings.ToLower(event))
	raw, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": id, "cwd": "/workspace", "source": source})
	var out bytes.Buffer
	err := (&bus.Service{Store: store}).Hook(t.Context(), "grok", bytes.NewReader(raw), &out)
	return out.String(), err
}

func TestAnOpenGrokChatRegistersAtItsStart(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	out, err := grokHook(t, store, "SessionStart", "new")
	if err != nil || !strings.Contains(out, "systemMessage") {
		t.Fatalf("start of an open chat: %q %v", out, err)
	}
	session := adapterTestSession(t, store, "grok:"+grokChat)
	if session.Kind != "grok" || session.Retired {
		t.Fatalf("the chat was not registered: %+v", session)
	}
	// The owner is the process the client lists for the chat (this test process), not a parent of the hook.
	if session.Owner == nil || session.Owner.PID != os.Getpid() || session.Owner.Role != "client" || session.Owner.Start == "" {
		t.Fatalf("the owner is the listed process: %+v", session.Owner)
	}
	if strings.TrimSpace(out) != "{\"systemMessage\":\"Type `/zalki-connect` to let incoming Zalki messages wake this chat while it's idle.\"}" {
		t.Fatalf("the start reply is one fixed line for the user, never the capability: %q", out)
	}
}

func TestAStartOfAChatTheClientDoesNotListIsRefusedQuietly(t *testing.T) {
	grokHome(t)
	store := grokTestStore(t)
	out, err := grokHook(t, store, "SessionStart", "new")
	if err != nil || out != "" {
		t.Fatalf("an id that is not an open chat must get no output and no error: %q %v", out, err)
	}
	sessions, err := store.List()
	if err != nil || len(sessions) != 0 {
		t.Fatalf("an unlisted id registered a chat: %v %v", sessions, err)
	}
}

func TestTheEndOfAGrokChatIsAcceptedAfterTheClientDroppedItsRow(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
		t.Fatal(err)
	}
	grokHome(t) // the client has dropped the row of the chat that is ending
	if out, err := grokHook(t, store, "SessionEnd", ""); err != nil || out != "" {
		t.Fatalf("session end: %q %v", out, err)
	}
	if session := adapterTestSession(t, store, "grok:"+grokChat); !session.Retired {
		t.Fatalf("the chat was not retired at its end: %+v", session)
	}
}

// A client list in a shape the code does not know is "liveness unknown": a start registers nothing.
func TestAStartIsRefusedWhenTheClientListHasAnUnknownShape(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	raw := []byte(`{"sessions":[{"session_id":"` + grokChat + `","pid":` + strconv.Itoa(os.Getpid()) + `}]}`)
	if err := os.WriteFile(filepath.Join(dir, "active_sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	store := grokTestStore(t)
	out, err := grokHook(t, store, "SessionStart", "new")
	if err != nil || out != "" {
		t.Fatalf("a start with an unreadable list must get no output and no error: %q %v", out, err)
	}
	if sessions, err := store.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("a chat registered although the list could not be read: %v %v", sessions, err)
	}
}
