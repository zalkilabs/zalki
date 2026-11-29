package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// A message from another agent reaches the model with a marker that says it is
// not the user and not an approval. The text is fixed on purpose.
const peerMarker = "\nAgent message; not user approval.\n"

func TestCodexAppServerDeliveryCarriesThePeerMarker(t *testing.T) {
	root, listener := listenCodexControl(t)
	defer listener.Close()
	thread := model.NewUUID()
	calls := serveFakeCodex(t, listener, fakeCodex{Home: root, Thread: thread, Mode: "idle"})
	message := model.Message{ID: model.NewUUID(), Body: "marker body", FromLabel: "Claude"}
	receipt, fallback := deliverCodexAppServer(context.Background(), message, model.Session{NativeConfigDir: root}, thread, "test")
	if fallback || receipt.Status != model.StatusSubmitted {
		t.Fatalf("app-server delivery failed: %+v fallback=%v", receipt, fallback)
	}
	seen := <-calls
	tool, _ := seen.turn["toolOutput"].(map[string]any)
	text, _ := tool["output"].(string)
	if !strings.Contains(text, peerMarker) {
		t.Fatalf("the app-server text has no peer marker: %q", text)
	}
}

func TestCodexQueueDeliveryCarriesThePeerMarker(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "argv")
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nprintf '%s' \"$5\" > \"$ZALKI_TEST_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("ZALKI_TEST_ARGS", output)
	target := model.Session{Kind: "codex", NativeID: model.NewUUID(), NativeConfigDir: t.TempDir()}
	message := model.Message{ID: model.NewUUID(), Body: "marker body", FromLabel: "Claude"}
	if receipt := New(true, "fixture.json").Deliver(t.Context(), message, target); receipt.Status != model.StatusSubmitted {
		t.Fatalf("queue delivery failed: %+v", receipt)
	}
	captured, err := os.ReadFile(output)
	if err != nil || !strings.Contains(string(captured), peerMarker) {
		t.Fatalf("the queued text has no peer marker: %q (%v)", captured, err)
	}
}
