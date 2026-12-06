package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// The client can run its start hook before it lists the chat: the start of a real hook waits for the row
// and registers the chat when the row comes in time.
func TestAStartWaitsForARowThatComesLate(t *testing.T) {
	grokHome(t)
	dir := os.Getenv("GROK_HOME")
	go func() {
		time.Sleep(150 * time.Millisecond)
		raw, _ := json.Marshal([]map[string]any{{"session_id": grokChat, "pid": os.Getpid(), "pid_start": 1, "cwd": "/workspace"}})
		_ = os.WriteFile(filepath.Join(dir, "active_sessions.json.new"), raw, 0o600)
		_ = os.Rename(filepath.Join(dir, "active_sessions.json.new"), filepath.Join(dir, "active_sessions.json"))
	}()
	store := grokTestStore(t)
	out, err := grokHook(t, store, "SessionStart", "new")
	if err != nil || !strings.Contains(out, "systemMessage") {
		t.Fatalf("a start whose row came late was refused: %q %v", out, err)
	}
	if session := adapterTestSession(t, store, "grok:"+grokChat); session.Retired || session.Owner == nil {
		t.Fatalf("the chat was not registered with its owner: %+v", session)
	}
}

// A chat whose start was missed is registered by its first prompt, with the owner the client lists, and the
// prompt writes nothing of a start's reply.
func TestTheFirstPromptRegistersAnOpenGrokChatWhoseStartWasMissed(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	out, err := grokHook(t, store, "UserPromptSubmit", "")
	if err != nil || strings.Contains(out, "systemMessage") {
		t.Fatalf("the prompt of a chat that was missed: %q %v", out, err)
	}
	session := adapterTestSession(t, store, "grok:"+grokChat)
	if session.Kind != "grok" || session.Retired || session.Owner == nil || session.Owner.PID != os.Getpid() {
		t.Fatalf("the prompt did not register the chat with its listed owner: %+v", session)
	}
}

// A resumed chat: its first start was refused (no row), the chat is retired later, and the prompt after
// the resume registers it again once the client lists it.
func TestThePromptOfAResumedGrokChatRegistersItAgain(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := grokHook(t, store, "SessionEnd", ""); err != nil {
		t.Fatal(err)
	}
	if session := adapterTestSession(t, store, "grok:"+grokChat); !session.Retired {
		t.Fatalf("the chat did not end: %+v", session)
	}
	if out, err := grokHook(t, store, "UserPromptSubmit", ""); err != nil || out != "" {
		t.Fatalf("the prompt after the resume: %q %v", out, err)
	}
	if session := adapterTestSession(t, store, "grok:"+grokChat); session.Retired {
		t.Fatalf("the prompt after the resume did not register the chat again: %+v", session)
	}
}

// The prompt of a chat that the client does not list registers nothing, and does not wait for a row.
func TestThePromptOfAnUnlistedGrokChatRegistersNothingAndDoesNotWait(t *testing.T) {
	grokHome(t)
	store := grokTestStore(t)
	started := time.Now()
	if out, err := grokHook(t, store, "UserPromptSubmit", ""); err != nil || out != "" {
		t.Fatalf("%q %v", out, err)
	}
	if time.Since(started) > time.Second {
		t.Fatalf("a prompt waited %v for the client's list", time.Since(started))
	}
	if sessions, err := store.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("an unlisted chat was registered by its prompt: %v %v", sessions, err)
	}
}

// grokHomeWithPID lists the chat with the process given, so a test can name a process that is gone.
func grokHomeWithPID(t *testing.T, id string, pid int) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	raw, _ := json.Marshal([]map[string]any{{"session_id": id, "pid": pid, "pid_start": 1, "cwd": "/workspace"}})
	if err := os.WriteFile(filepath.Join(dir, "active_sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A retired chat is registered again at its prompt only under the checks of a start: the chat is listed
// AND its process runs. A row whose process is gone leaves the chat retired.
func TestARetiredGrokChatListedWithAGoneProcessStaysRetired(t *testing.T) {
	grokHome(t, grokChat)
	store := grokTestStore(t)
	if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
		t.Fatal(err)
	}
	if _, err := grokHook(t, store, "SessionEnd", ""); err != nil {
		t.Fatal(err)
	}
	before := adapterTestSession(t, store, "grok:"+grokChat)
	if !before.Retired {
		t.Fatalf("the chat did not end: %+v", before)
	}
	cmd := exec.CommandContext(t.Context(), "true")
	if err := cmd.Run(); err != nil {
		t.Skip("no true command")
	}
	grokHomeWithPID(t, grokChat, cmd.Process.Pid)
	if out, err := grokHook(t, store, "UserPromptSubmit", ""); err != nil || out != "" {
		t.Fatalf("the prompt: %q %v", out, err)
	}
	after := adapterTestSession(t, store, "grok:"+grokChat)
	if !after.Retired || after.Generation != before.Generation || after.KeyHash != before.KeyHash {
		t.Fatalf("a row with a gone process revived the chat or changed its generation or key: %+v", after)
	}
}

// The prompt of another chat id than the one the client names in its variables registers nothing, and a
// chat is never registered under the id of another chat.
func TestAPromptWhoseChatIdIsNotTheClientsRegistersNothing(t *testing.T) {
	const other = "00000000-0000-4000-8000-000000000001"
	grokHome(t, grokChat, other)
	store := grokTestStore(t)
	t.Setenv("GROK_SESSION_ID", other)
	t.Setenv("GROK_HOOK_EVENT", "user_prompt_submit")
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": grokChat, "cwd": "/workspace"})
	var out bytes.Buffer
	if err := (&bus.Service{Store: store}).Hook(t.Context(), "grok", bytes.NewReader(raw), &out); err != nil || out.Len() != 0 {
		t.Fatalf("%q %v", out.String(), err)
	}
	if sessions, err := store.List(); err != nil || len(sessions) != 0 {
		t.Fatalf("a prompt under another chat's variables registered a chat: %v %v", sessions, err)
	}
}
