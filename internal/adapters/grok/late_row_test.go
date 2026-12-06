package grok

import (
	"os"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
)

// The wait of a start is short in tests: a start of a chat that is not listed must not slow them down.
func init() { rowWait = 10 * time.Millisecond }

// lateRow replaces the pause between two looks: the n-th pause runs do, so a test decides when the client
// writes its row. It returns how many pauses were made.
func lateRow(t *testing.T, do func(pause int)) *int {
	t.Helper()
	pauses := 0
	old := sleepForRow
	oldWait := rowWait
	sleepForRow = func(time.Duration) { pauses++; do(pauses) }
	t.Cleanup(func() { sleepForRow, rowWait = old, oldWait })
	return &pauses
}

func startEvent() agent.HookInput {
	return agent.HookInput{SessionID: chatID, Event: "SessionStart"}
}

func TestAStartWaitsForARowThatTheClientWritesLate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	clientEnv(t, chatID, "session_start")
	pauses := lateRow(t, func(n int) {
		if n == 3 {
			writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
		}
	})
	rowWait = 20 * rowPoll
	if got := (Adapter{}).ForeignClient(startEvent(), true); len(got) != 0 {
		t.Fatalf("a row that came during the wait was refused: %v", got)
	}
	if *pauses != 3 {
		t.Fatalf("the start waited %d pauses, want 3 (it stops when the row is there)", *pauses)
	}
}

func TestAStartWithNoRowIsRefusedAfterABoundedWait(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	clientEnv(t, chatID, "session_start")
	pauses := lateRow(t, func(int) {})
	rowWait = 20 * rowPoll
	got := (Adapter{}).ForeignClient(startEvent(), true)
	if len(got) != 1 || got[0] != "not_listed" {
		t.Fatalf("a chat that is never listed gave %v, want not_listed", got)
	}
	if want := int(rowWait / rowPoll); *pauses != want {
		t.Fatalf("the start waited %d pauses, want the bound %d", *pauses, want)
	}
}

func TestAStartOfAResumedChatWaitsForTheNewProcess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	clientEnv(t, chatID, "session_start")
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": deadPID(t)}})
	lateRow(t, func(n int) {
		if n == 2 {
			writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
		}
	})
	rowWait = 20 * rowPoll
	if got := (Adapter{}).ForeignClient(startEvent(), true); len(got) != 0 {
		t.Fatalf("a resumed chat whose row got its new process was refused: %v", got)
	}
}

func TestOnlyAStartWaitsAndOnlyForTheAdaptersOwnJudgement(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	clientEnv(t, chatID, "user_prompt_submit")
	pauses := lateRow(t, func(int) {})
	rowWait = 20 * rowPoll
	if got := (Adapter{}).ForeignClient(agent.HookInput{SessionID: chatID, Event: "UserPromptSubmit"}, true); len(got) != 0 {
		t.Fatalf("a prompt was judged by the list: %v", got)
	}
	if (Adapter{}).ClaimsCall(startEvent()) {
		t.Fatal("a start of a chat that is not listed was claimed")
	}
	if *pauses != 0 {
		t.Fatalf("a call that is not a start of this adapter's own judgement waited %d pauses", *pauses)
	}
}

func TestThePromptOfAChatCanStartIt(t *testing.T) {
	if !(Adapter{}).Descriptor().Lifecycle.StartsOnPrompt {
		t.Fatal("the first prompt of a chat that the start missed does not register it")
	}
}

func TestAPromptThatIsJudgedAsAStartDoesNotWait(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GROK_HOME", dir)
	clientEnv(t, chatID, "user_prompt_submit")
	pauses := lateRow(t, func(int) {})
	rowWait = 20 * rowPoll
	asked := agent.HookInput{SessionID: chatID, Event: "SessionStart", StartOnPrompt: true}
	if got := (Adapter{}).ForeignClient(asked, true); len(got) != 1 || got[0] != "not_listed" {
		t.Fatalf("a prompt of a chat that is not listed gave %v", got)
	}
	if *pauses != 0 {
		t.Fatalf("a prompt waited %d pauses for the list", *pauses)
	}
	writeRows(t, dir, []map[string]any{{"session_id": chatID, "pid": os.Getpid()}})
	if got := (Adapter{}).ForeignClient(asked, true); len(got) != 0 {
		t.Fatalf("a prompt of a listed chat was refused: %v", got)
	}
}
