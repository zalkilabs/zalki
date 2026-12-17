package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestCodexUnloadedThreadQueueOutcome(t *testing.T) {
	const wait = "The Codex chat is not loaded right now. The message waits until the chat is resumed."
	const refused = "unavailable: The Codex chat is not loaded right now. The queue fallback is off, so the message was not sent."
	for _, test := range []struct {
		mode, wantOutput, wantError string
		allow, failQueue, ranQueue  bool
		status                      model.DeliveryStatus
	}{
		{mode: "not-loaded", allow: true, ranQueue: true, status: model.StatusSubmitted, wantOutput: wait},
		{mode: "read-not-loaded", allow: true, ranQueue: true, status: model.StatusSubmitted, wantOutput: wait},
		{mode: "not-loaded", status: model.StatusNotSent, wantError: refused},
		{mode: "not-loaded", allow: true, failQueue: true, ranQueue: true, status: model.StatusCommandFailed, wantError: "exit status 1"},
		{mode: "unrecognized-status", allow: true, ranQueue: true, status: model.StatusSubmitted},
		{mode: "missing-page-data", allow: true, ranQueue: true, status: model.StatusSubmitted},
		{mode: "repeated-cursor", allow: true, ranQueue: true, status: model.StatusSubmitted},
		{mode: "capped-list", allow: true, ranQueue: true, status: model.StatusSubmitted},
		{mode: "no-app-server", allow: true, ranQueue: true, status: model.StatusSubmitted},
		{mode: "no-app-server", status: model.StatusNotSent, wantError: "unavailable: Codex app-server delivery is unavailable for this session and the queue fallback is off."},
		{mode: "idle", status: model.StatusSubmitted, wantOutput: "started_idle_turn"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			receipt, queued := runCodexQueueOutcome(t, test.mode, test.allow, test.failQueue)
			if receipt.Status != test.status || receipt.Output != test.wantOutput || queued != test.ranQueue {
				t.Fatalf("receipt status=%q output=%q invoked queue=%t, want status=%q output=%q invoked queue=%t",
					receipt.Status, receipt.Output, queued, test.status, test.wantOutput, test.ranQueue)
			}
			if !strings.HasPrefix(receipt.Error, test.wantError) || (test.wantError == "" && receipt.Error != "") {
				t.Fatalf("receipt error=%q, want prefix %q", receipt.Error, test.wantError)
			}
		})
	}
}

func runCodexQueueOutcome(t *testing.T, mode string, allow, failQueue bool) (model.Receipt, bool) {
	t.Helper()
	marker := queueSpy(t)
	if failQueue {
		path := filepath.Join(filepath.Dir(marker), "codex")
		script, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(script, []byte("exit 1\n")...), 0700); err != nil {
			t.Fatal(err)
		}
	}
	thread := model.NewUUID()
	root := t.TempDir()
	if mode != "no-app-server" {
		profile, listener := listenCodexControl(t)
		t.Cleanup(func() { _ = listener.Close() })
		threadStatus := map[string]string{"read-not-loaded": "notLoaded", "unrecognized-status": "unrecognizedStatus"}[mode]
		serveFakeCodex(t, listener, fakeCodex{Home: profile, Thread: thread, Mode: mode, ThreadStatus: threadStatus})
		root = profile
	}
	target := model.Session{Kind: "codex", ID: "codex:" + thread, NativeID: thread, NativeConfigDir: root}
	message := model.Message{ID: model.NewUUID(), To: target.ID, Body: "fixture message"}
	receipt := New(allow, "fixture.json").Deliver(t.Context(), message, target)
	return receipt, queueMarked(t, marker)
}

// deliverToErroredThread delivers a message to a thread in the status systemError
// whose newest turn is described by spec, and returns the receipt, whether the
// queue ran and the methods the fake app-server saw.
func deliverToErroredThread(t *testing.T, spec fakeCodex, allow bool) (model.Receipt, bool, []string) {
	t.Helper()
	marker := queueSpy(t)
	root, listener := listenCodexControl(t)
	t.Cleanup(func() { _ = listener.Close() })
	thread := model.NewUUID()
	spec.Home, spec.Thread, spec.ThreadStatus = root, thread, "systemError"
	calls := serveFakeCodex(t, listener, spec)
	target := model.Session{Kind: "codex", ID: "codex:" + thread, NativeID: thread, NativeConfigDir: root}
	message := model.Message{ID: model.NewUUID(), To: target.ID, Body: "fixture message"}
	receipt := New(allow, "fixture.json").Deliver(t.Context(), message, target)
	var methods []string
	select {
	case seen := <-calls:
		methods = seen.methods
	case <-time.After(3 * time.Second):
	}
	return receipt, queueMarked(t, marker), methods
}

func TestAMessageToAThreadInErrorStartsATurnOnlyAfterAFailedTurn(t *testing.T) {
	for _, allow := range []bool{false, true} {
		fallback := map[bool]string{false: "fallback off ", true: "fallback on "}[allow]
		t.Run(fallback+"failed turn", func(t *testing.T) { checkErroredThreadStartsATurn(t, allow) })
		for _, last := range []string{"inProgress", "interrupted", "completed", "paused", "", "none", "broken"} {
			t.Run(fallback+"newest turn "+last, func(t *testing.T) { checkErroredThreadKeepsTheOldOutcome(t, allow, last) })
		}
	}
}

// checkErroredThreadStartsATurn expects one turn/start and no queue.
func checkErroredThreadStartsATurn(t *testing.T, allow bool) {
	t.Helper()
	const started = "initialize,initialized,thread/loaded/list,thread/read,thread/turns/list,turn/start"
	receipt, queued, methods := deliverToErroredThread(t, fakeCodex{LastTurn: "failed", TurnDone: time.Now().Unix()}, allow)
	if receipt.Status != model.StatusSubmitted || receipt.Output != "started_idle_turn" || queued || strings.Join(methods, ",") != started {
		t.Fatalf("allow=%v: status=%q output=%q queued=%v methods=%v", allow, receipt.Status, receipt.Output, queued, methods)
	}
}

// checkErroredThreadKeepsTheOldOutcome expects no turn/start: the queue when the
// fallback is on, the refusal when it is off.
func checkErroredThreadKeepsTheOldOutcome(t *testing.T, allow bool, last string) {
	t.Helper()
	const refused = "unavailable: Codex app-server delivery is unavailable for this session and the queue fallback is off."
	receipt, queued, methods := deliverToErroredThread(t, fakeCodex{LastTurn: last, TurnDone: time.Now().Unix()}, allow)
	if slices.Contains(methods, "turn/start") {
		t.Fatalf("allow=%v: a turn was started: %v", allow, methods)
	}
	if allow && (receipt.Status != model.StatusSubmitted || !queued) {
		t.Fatalf("allow=%v: status=%q queued=%v, want the queue", allow, receipt.Status, queued)
	}
	if !allow && (receipt.Status != model.StatusNotSent || queued || !strings.HasPrefix(receipt.Error, refused)) {
		t.Fatalf("allow=%v: status=%q error=%q queued=%v, want the refusal as before", allow, receipt.Status, receipt.Error, queued)
	}
}

func TestAMessageToAThreadInErrorKeepsTheOutcomeOfAFailedStart(t *testing.T) {
	receipt, queued, methods := deliverToErroredThread(t, fakeCodex{LastTurn: "failed", TurnDone: time.Now().Unix(), Mode: "internal"}, true)
	starts := 0
	for _, method := range methods {
		if method == "turn/start" {
			starts++
		}
	}
	if starts != 1 || queued || receipt.Status != model.StatusUnknownWrite {
		t.Fatalf("status=%q queued=%v turn/start calls=%d: an internal error after turn/start is uncertain, with no second try", receipt.Status, queued, starts)
	}
}
