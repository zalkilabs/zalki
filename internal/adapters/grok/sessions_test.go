package grok

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

const chatID = "9a262261-6957-4d4c-bfc5-15a1cb75f312"

func writeRows(t *testing.T, dir string, rows any) {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "active_sessions.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// deadPID is the pid of a process that has run and been reaped.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "true")
	if err := cmd.Run(); err != nil {
		t.Skip("no true command")
	}
	return cmd.Process.Pid
}

func TestOpenChatNeedsAListedRowWithARunningProcess(t *testing.T) {
	dir := t.TempDir()
	row := func(id string, pid int) []map[string]any {
		return []map[string]any{{"session_id": id, "pid": pid, "pid_start": 1, "cwd": "/x", "opened_at": "2026-12-03T00:00:00Z"}}
	}
	cases := []struct {
		name string
		rows any
		id   string
		want bool
	}{
		{"listed and running", row(chatID, os.Getpid()), chatID, true},
		{"the id may differ in case", row(strings.ToUpper(chatID), os.Getpid()), chatID, true},
		{"another chat is listed", row("00000000-0000-4000-8000-000000000001", os.Getpid()), chatID, false},
		{"listed but its process is gone", row(chatID, deadPID(t)), chatID, false},
		{"pid zero", row(chatID, 0), chatID, false},
		{"pid one", row(chatID, 1), chatID, false},
		{"negative pid", row(chatID, -5), chatID, false},
		{"empty list", []any{}, chatID, false},
		{"not a list", map[string]any{"session_id": chatID, "pid": os.Getpid()}, chatID, false},
		{"empty id", row("", os.Getpid()), "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writeRows(t, dir, tc.rows)
			if got := openChat(dir, tc.id); got != tc.want {
				t.Fatalf("openChat = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpenChatRefusesAFileItCannotTrust(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active_sessions.json")
	if openChat(dir, chatID) || openChat("", chatID) {
		t.Fatal("a missing file or folder listed a chat")
	}
	pid := os.Getpid()
	shapes := map[string]string{
		"not json": "{", "empty": "", "wrong type": `[{"session_id": 5, "pid": "x"}]`, "too big": `[` + strings.Repeat(" ", maxSessionsFile+10) + `]`,
		// A file the code does not know is "liveness unknown": no chat is listed, whatever the file says.
		"an object around the rows": fmt.Sprintf(`{"sessions":[{"session_id":%q,"pid":%d}]}`, chatID, pid),
		"rows keyed by id":          fmt.Sprintf(`{%q:{"pid":%d}}`, chatID, pid),
		"renamed id field":          fmt.Sprintf(`[{"sessionId":%q,"pid":%d}]`, chatID, pid),
		"renamed pid field":         fmt.Sprintf(`[{"session_id":%q,"process_id":%d}]`, chatID, pid),
		"no pid":                    fmt.Sprintf(`[{"session_id":%q}]`, chatID),
	}
	for name, content := range shapes {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if openChat(dir, chatID) || ownerOf(dir, chatID) != nil {
			t.Fatalf("%s: listed a chat or named an owner", name)
		}
	}
	target := filepath.Join(dir, "elsewhere.json")
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if openChat(dir, chatID) {
		t.Fatal("a link in place of the file was followed")
	}
}

func clientEnv(t *testing.T, id, event string) {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", id)
	t.Setenv("GROK_HOOK_EVENT", event)
}

func TestForeignClientNeedsTheChatsOwnVariablesAndAnOpenChat(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
	adapter := Adapter{}
	start := agent.HookInput{SessionID: chatID, Event: "SessionStart"}
	cases := []struct {
		name    string
		id, ev  string
		input   agent.HookInput
		decoded bool
		want    []string
	}{
		{"an open chat starts", chatID, "session_start", start, true, nil},
		{"no chat id variable", "", "session_start", start, true, []string{"env"}},
		{"no event variable", chatID, "", start, true, []string{"env"}},
		{"input not decoded: only the variables decide", chatID, "session_start", agent.HookInput{}, false, nil},
		{"input not decoded and no variables", "", "", agent.HookInput{}, false, []string{"env"}},
		{"the input names another chat", chatID, "session_start", agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001", Event: "SessionStart"}, true, []string{"session"}},
		{"a start from a chat that is not listed", "00000000-0000-4000-8000-000000000001", "session_start", agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001", Event: "SessionStart"}, true, []string{"not_listed"}},
		{"another event of a chat that is not listed is not refused", "00000000-0000-4000-8000-000000000001", "stop", agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001", Event: "Stop"}, true, nil},
		{"the end of a chat whose row is gone", "00000000-0000-4000-8000-000000000001", "session_end", agent.HookInput{SessionID: "00000000-0000-4000-8000-000000000001", Event: "SessionEnd"}, true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientEnv(t, tc.id, tc.ev)
			got := adapter.ForeignClient(tc.input, tc.decoded)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAStartWithAnInvalidClientFolderIsNotListed(t *testing.T) {
	t.Setenv("GROK_HOME", "relative/folder")
	clientEnv(t, chatID, "session_start")
	if got := (Adapter{}).ForeignClient(agent.HookInput{SessionID: chatID, Event: "SessionStart"}, true); strings.Join(got, ",") != "not_listed" {
		t.Fatalf("got %v", got)
	}
}

func TestOwnerOfIsTheListedProcessWithItsFingerprint(t *testing.T) {
	dir := t.TempDir()
	self, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Skip("this process cannot be read here")
	}
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid(), "pid_start": 1}})
	got := ownerOf(dir, chatID)
	if got == nil || got.PID != os.Getpid() || got.Start != self.Start || got.Role != "client" {
		t.Fatalf("owner: %+v", got)
	}
	if ownerOf(dir, "00000000-0000-4000-8000-000000000001") != nil || ownerOf("", chatID) != nil || ownerOf(dir, "") != nil {
		t.Fatal("an owner was named for a chat that is not listed")
	}
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": deadPID(t)}})
	if ownerOf(dir, chatID) != nil {
		t.Fatal("an owner was named for a process that is gone")
	}
}

func TestRegisterHookNamesTheOwnerAndKeepsAChatThatIsAlreadyRegistered(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
	for _, source := range []string{"new", "load", ""} {
		got, err := (Adapter{}).RegisterHook(agent.HookInput{SessionID: chatID, Source: source})
		if err != nil || got.Owner == nil || got.Owner.PID != os.Getpid() || !got.PreserveGeneration || !got.KeepCredential || got.PreserveUnlessLive || got.Endpoint != nil {
			t.Fatalf("source %q: %+v %v", source, got, err)
		}
	}
}

// zombiePID is the pid of a process that has exited and has not been reaped.
func zombiePID(t *testing.T) (int, func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "true")
	if err := cmd.Start(); err != nil {
		t.Skip("no true command")
	}
	for range 200 {
		if info, err := procwatch.Read(cmd.Process.Pid); err == nil && info.Zombie {
			return cmd.Process.Pid, func() { _ = cmd.Wait() }
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = cmd.Wait()
	t.Skip("the process did not stay a zombie here")
	return 0, nil
}

func TestAZombieIsNotARunningChat(t *testing.T) {
	dir := t.TempDir()
	pid, reap := zombiePID(t)
	defer reap()
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": pid}})
	if openChat(dir, chatID) || ownerOf(dir, chatID) != nil {
		t.Fatal("a process that has exited was taken for the process of an open chat")
	}
}
