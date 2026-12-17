package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// activity is the last activity Zalki stored in these tests: a whole second and 900 ms.
var activity = time.Date(2026, 12, 16, 6, 0, 0, 900_000_000, time.UTC)

// askLastTurn runs LastFailedTurn against a fake control socket and returns the
// answer, the time of the failure, the methods the fake saw and how long the call took.
func askLastTurn(t *testing.T, spec fakeCodex, wait time.Duration) (bool, time.Time, observedCodex, time.Duration) {
	t.Helper()
	root, listener := listenCodexControl(t)
	defer listener.Close()
	spec.Home, spec.Thread = root, model.NewUUID()
	calls := serveFakeCodex(t, listener, spec)
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	started := time.Now()
	v := model.Session{Kind: "codex", NativeID: spec.Thread, NativeConfigDir: root, UpdatedAt: activity.Format(time.RFC3339Nano)}
	at, answer := New(false, "fixture.json").LastFailedTurn(ctx, v)
	took := time.Since(started)
	select {
	case seen := <-calls:
		return answer, at, seen, took
	case <-time.After(3 * time.Second):
		return answer, at, observedCodex{}, took
	}
}

func TestOnlyAFailedTurnOfAThreadInErrorCounts(t *testing.T) {
	const asks = "initialize,initialized,thread/read,thread/turns/list"
	second := activity.Unix()
	for _, test := range []struct {
		name    string
		spec    fakeCodex
		want    bool
		methods string
	}{
		{"error, failed, completed after the activity", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: second + 60}, true, asks},
		{"error, failed, completed in the same second", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: second}, true, asks},
		{"error, failed, completed in the future", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: time.Now().Add(time.Hour).Unix()}, false, asks},
		{"error, failed, completed just now", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: time.Now().Unix()}, true, asks},
		{"error, failed, completed the second before", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: second - 1}, true, asks},
		{"error, failed, completed long before", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: second - 3600}, true, asks},
		{"error, failed, no completion time", fakeCodex{ThreadStatus: "systemError", LastTurn: "failed"}, false, asks},
		{"error, completed", fakeCodex{ThreadStatus: "systemError", LastTurn: "completed", TurnDone: second + 60}, false, asks},
		{"error, interrupted", fakeCodex{ThreadStatus: "systemError", LastTurn: "interrupted", TurnDone: second + 60}, false, asks},
		{"error, in progress", fakeCodex{ThreadStatus: "systemError", LastTurn: "inProgress", TurnDone: second + 60}, false, asks},
		{"error, unknown turn status", fakeCodex{ThreadStatus: "systemError", LastTurn: "paused", TurnDone: second + 60}, false, asks},
		{"error, no turn", fakeCodex{ThreadStatus: "systemError"}, false, asks},
		{"error, no turn list method", fakeCodex{ThreadStatus: "systemError", LastTurn: "none"}, false, asks},
		{"error, an answer without a list", fakeCodex{ThreadStatus: "systemError", LastTurn: "broken"}, false, asks},
		{"idle, failed turn", fakeCodex{ThreadStatus: "idle", LastTurn: "failed", TurnDone: second + 60}, false, "initialize,initialized,thread/read"},
		{"active, failed turn", fakeCodex{Mode: "busy", LastTurn: "failed", TurnDone: second + 60}, false, "initialize,initialized,thread/read"},
		{"waiting for approval", fakeCodex{Mode: "approval", LastTurn: "failed", TurnDone: second + 60}, false, "initialize,initialized,thread/read"},
		{"not loaded", fakeCodex{ThreadStatus: "notLoaded", LastTurn: "failed", TurnDone: second + 60}, false, "initialize,initialized,thread/read"},
		{"another thread answers", fakeCodex{Mode: "identity", LastTurn: "failed", TurnDone: second + 60}, false, "initialize,initialized,thread/read"},
		{"another profile answers", fakeCodex{ThreadStatus: "systemError", Mode: "home", LastTurn: "failed", TurnDone: second + 60}, false, "initialize"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, at, seen, _ := askLastTurn(t, test.spec, 5*time.Second)
			if got != test.want {
				t.Fatalf("answer = %v, want %v", got, test.want)
			}
			if got && (at.Unix() != test.spec.TurnDone || at.Nanosecond() != 0) {
				t.Fatalf("time = %v, want the whole second %d", at, test.spec.TurnDone)
			}
			if strings.Join(seen.methods, ",") != test.methods || len(seen.forbidden) != 0 {
				t.Fatalf("methods = %v, forbidden = %v, want %s and no session-changing method", seen.methods, seen.forbidden, test.methods)
			}
		})
	}
}

func TestNoAnswerWhenTheAppServerIsNotThereOrTheSessionIsIncomplete(t *testing.T) {
	failed := fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: activity.Unix() + 60}
	for _, mode := range []string{"closed", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			spec := failed
			spec.Mode = mode
			if got, _, _, _ := askLastTurn(t, spec, 5*time.Second); got {
				t.Fatal("answered yes without an app-server")
			}
		})
	}
	root := t.TempDir()
	thread := model.NewUUID()
	stored := activity.Format(time.RFC3339Nano)
	adapter := New(false, "fixture.json")
	for name, session := range map[string]model.Session{
		"no socket":        {Kind: "codex", NativeID: thread, NativeConfigDir: root, UpdatedAt: stored},
		"no profile":       {Kind: "codex", NativeID: thread, UpdatedAt: stored},
		"relative profile": {Kind: "codex", NativeID: thread, NativeConfigDir: "profile", UpdatedAt: stored},
		"bad thread id":    {Kind: "codex", NativeID: "not-a-thread", NativeConfigDir: root, UpdatedAt: stored},
	} {
		if _, ok := adapter.LastFailedTurn(t.Context(), session); ok {
			t.Fatalf("%s: answered yes", name)
		}
	}
	if err := os.Mkdir(filepath.Join(root, codexControlDirName), 0700); err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.LastFailedTurn(t.Context(), model.Session{Kind: "codex", NativeID: thread, NativeConfigDir: root, UpdatedAt: stored}); ok {
		t.Fatal("empty control folder: answered yes")
	}
}

func TestASlowAppServerGivesNoAnswerWithinTheTimeLimit(t *testing.T) {
	slow := fakeCodex{ThreadStatus: "systemError", LastTurn: "failed", TurnDone: activity.Unix() + 60, BeforeResponse: func(method string) {
		if method == "thread/read" {
			time.Sleep(2 * time.Second)
		}
	}}
	got, _, _, took := askLastTurn(t, slow, 200*time.Millisecond)
	if got || took > time.Second {
		t.Fatalf("answer = %v after %v", got, took)
	}
}

func TestTheCodexAdapterCanBeAskedAboutAFailedTurn(t *testing.T) {
	var adapter agent.Adapter = New(false, "fixture.json")
	if _, ok := adapter.(agent.TurnFailedAdapter); !ok {
		t.Fatal("the Codex adapter does not answer the question about a failed turn")
	}
}
