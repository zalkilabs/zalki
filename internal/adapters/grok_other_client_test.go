package adapters_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/claude"
	"github.com/zalkilabs/zalki/internal/adapters/cursor"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// claudeAndGrokStore is a store whose registry holds both clients, as it does once Grok Build is offered.
//
// Cursor is in it too: it is no claimer and its kind sorts between the two others, so a search for a claim
// has to go past it.
func claudeAndGrokStore(t *testing.T) bus.Store {
	t.Helper()
	registry, err := agent.NewRegistry(claude.New(), cursor.New(), grok.New())
	if err != nil {
		t.Fatal(err)
	}
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The record of refused calls is written only into a state folder that exists, as it does in use.
	if err := os.MkdirAll(store.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return store
}

// claudeHookFor sends a Claude Code hook call for the chat id, as the client's hook command receives it.
func claudeHookFor(t *testing.T, store bus.Store, event, id string) error {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": id, "cwd": "/workspace", "transcript_path": "/workspace/t.jsonl", "source": "startup"})
	return (&bus.Service{Store: store}).Hook(t.Context(), "claude", bytes.NewReader(raw), &bytes.Buffer{})
}

// hasSession says whether the store holds a record for the session id.
func hasSession(t *testing.T, store bus.Store, id string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(id, ":", "_")+".json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// A Grok Build chat that runs inside a Claude Code shell runs Claude's hook command too, with the
// variables of both clients. Claude's command would fail on the session mismatch; it is refused instead,
// and the chat registers once, through its own hook command.
func TestAGrokChatInsideAClaudeShellRegistersOnceAndClaudeStaysOut(t *testing.T) {
	grokHome(t, grokChat)
	store := claudeAndGrokStore(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", model.NewUUID())
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "sessionstart")
	if err := claudeHookFor(t, store, "SessionStart", grokChat); err != nil {
		t.Fatalf("Claude's command failed for a call of the other client: %v", err)
	}
	if hasSession(t, store, "claude:"+grokChat) {
		t.Fatal("Claude registered a chat that Grok Build claimed")
	}
	foreign := store.ForeignHooks()
	if len(foreign) != 1 || foreign[0].Kind != "claude" || foreign[0].Count != 1 || foreign[0].Checks["other_client"] != 1 {
		t.Fatalf("the refused call is counted for Claude with the one word other_client: %+v", foreign)
	}
	if _, err := grokHook(t, store, "SessionStart", "new"); err != nil {
		t.Fatal(err)
	}
	if !hasSession(t, store, "grok:"+grokChat) || hasSession(t, store, "claude:"+grokChat) {
		t.Fatal("the chat must be registered once, as a Grok Build chat")
	}
}

// A Claude Code session started inside a Grok Build shell inherits the chat id but not the hook event,
// so Grok Build does not claim its calls.
func TestARealClaudeSessionInsideAGrokShellIsNotClaimed(t *testing.T) {
	grokHome(t, grokChat)
	store := claudeAndGrokStore(t)
	claudeID := model.NewUUID()
	_, endpoint := listenClaudeSocket(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
	t.Setenv("CLAUDE_CODE_SESSION_ID", claudeID)
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "")
	if err := claudeHookFor(t, store, "SessionStart", claudeID); err != nil {
		t.Fatal(err)
	}
	if !hasSession(t, store, "claude:"+claudeID) {
		t.Fatal("a real Claude session was not registered")
	}
	if len(store.ForeignHooks()) != 0 {
		t.Fatal("a real Claude session was refused as another client's")
	}
}

// The claim needs every mark. Each missing mark leaves the call to Claude, which judges it as before.
func TestAClaudeCallThatLacksAMarkOfGrokBuildIsNotClaimed(t *testing.T) {
	other := model.NewUUID()
	cases := map[string]struct {
		listed         []string
		id, hookEvent  string
		sessionInInput string
	}{
		"the chat id of the environment is not the input's": {listed: []string{grokChat}, id: other, hookEvent: "sessionstart", sessionInInput: grokChat},
		"the hook event is missing":                         {listed: []string{grokChat}, id: grokChat, hookEvent: "", sessionInInput: grokChat},
		"a start from a chat the client does not list":      {listed: []string{other}, id: grokChat, hookEvent: "sessionstart", sessionInInput: grokChat},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			grokHome(t, c.listed...)
			store := claudeAndGrokStore(t)
			claudeID := model.NewUUID()
			_, endpoint := listenClaudeSocket(t)
			t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", endpoint.Path)
			t.Setenv("CLAUDE_CODE_SESSION_ID", claudeID)
			t.Setenv("GROK_SESSION_ID", c.id)
			t.Setenv("GROK_HOOK_EVENT", c.hookEvent)
			if err := claudeHookFor(t, store, "SessionStart", c.sessionInInput); err == nil {
				t.Fatal("Claude accepted a call whose session is not its own: the mismatch error is the check that protects its sessions")
			}
			if err := claudeHookFor(t, store, "SessionStart", claudeID); err != nil || !hasSession(t, store, "claude:"+claudeID) {
				t.Fatalf("Claude's own call was refused: %v", err)
			}
			if len(store.ForeignHooks()) != 0 {
				t.Fatalf("a call without the marks was refused as another client's: %+v", store.ForeignHooks())
			}
		})
	}
}

// Without Grok Build in the registry nothing changes for Claude: the mismatch error stays an error.
func TestAClaudeOnlyRegistryKeepsItsSessionMismatchError(t *testing.T) {
	grokHome(t, grokChat)
	registry, err := agent.NewRegistry(claude.New())
	if err != nil {
		t.Fatal(err)
	}
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", model.NewUUID())
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "sessionstart")
	if err := claudeHookFor(t, store, "SessionStart", grokChat); err == nil || strings.Contains(err.Error(), "other_client") {
		t.Fatalf("with no claimer the call must fail on the session mismatch: %v", err)
	}
	if len(store.ForeignHooks()) != 0 {
		t.Fatal("a refusal was recorded without a claimer")
	}
}

// The end of a chat can come after the client dropped its row; Claude's command still leaves it to Grok Build.
func TestTheEndOfAGrokChatAfterItsRowWasDroppedIsStillClaimed(t *testing.T) {
	grokHome(t)
	store := claudeAndGrokStore(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", model.NewUUID())
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "sessionend")
	if err := claudeHookFor(t, store, "SessionEnd", grokChat); err != nil {
		t.Fatalf("Claude's command failed for the end of a Grok Build chat: %v", err)
	}
	if foreign := store.ForeignHooks(); len(foreign) != 1 || foreign[0].Checks["other_client"] != 1 {
		t.Fatalf("the end was not refused as the other client's: %+v", foreign)
	}
}

// A call that cannot be decoded is judged only by its own adapter: the chat id it names cannot be trusted
// yet, so no other client claims it, and it is not counted as another client's call.
func TestAClaudeCallThatCannotBeDecodedIsNotClaimedByGrokBuild(t *testing.T) {
	grokHome(t, grokChat)
	store := claudeAndGrokStore(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", model.NewUUID())
	t.Setenv("GROK_SESSION_ID", grokChat)
	t.Setenv("GROK_HOOK_EVENT", "sessionstart")
	// The chat id and the event are right; the working folder has the wrong type, so the decode fails.
	raw := `{"hook_event_name":"SessionStart","session_id":"` + grokChat + `","cwd":5,"transcript_path":"/workspace/t.jsonl"}`
	_ = (&bus.Service{Store: store}).Hook(t.Context(), "claude", strings.NewReader(raw), &bytes.Buffer{})
	if foreign := store.ForeignHooks(); len(foreign) != 0 {
		t.Fatalf("a call that did not decode was refused as another client's: %+v", foreign)
	}
}
