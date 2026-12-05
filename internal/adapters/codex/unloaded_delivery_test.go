package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		threadStatus := map[string]string{"read-not-loaded": "notLoaded", "unrecognized-status": "systemError"}[mode]
		serveFakeCodex(t, listener, fakeCodex{Home: profile, Thread: thread, Mode: mode, ThreadStatus: threadStatus})
		root = profile
	}
	target := model.Session{Kind: "codex", ID: "codex:" + thread, NativeID: thread, NativeConfigDir: root}
	message := model.Message{ID: model.NewUUID(), To: target.ID, Body: "fixture message"}
	receipt := New(allow, "fixture.json").Deliver(t.Context(), message, target)
	return receipt, queueMarked(t, marker)
}
