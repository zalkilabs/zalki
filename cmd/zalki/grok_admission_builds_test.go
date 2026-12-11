package main

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

func TestAdmissionNormalDifferentBuildsShareRules(t *testing.T) {
	other := os.Getenv("ZALKI_ADMISSION_OTHER_BINARY")
	if other == "" {
		t.Skip("pinned alternate-build binary not supplied")
	}
	w := newNormalDayWorld(t)
	first, err := os.ReadFile(w.binary)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(first) == sha256.Sum256(second) {
		t.Fatal("two-build control used the same executable")
	}
	a := w.chat("build-a", os.Getpid(), "")
	b := w.chat("build-b", normalDayOwner(t), other)
	keyA := normalDayKey(t, w.hook(a, "PostToolUse", "zalki__list_agents", nil))
	keyB := normalDayKey(t, w.hook(b, "PostToolUse", "zalki__list_agents", nil))
	clientA, clientB := w.client(a), w.client(b)
	normalDaySend(t, clientA, a, keyA, b.actor(), "old build to different build before target activity")
	normalDaySend(t, clientB, b, keyB, a.actor(), "different build to old build")
	// Both executables must preserve an arrival hold, despite sharing rules.
	w.chat("build-replacement", os.Getpid(), "")
	for _, binary := range []string{w.binary, other} {
		sender := b
		sender.binary = binary
		result := normalDayCall(t, w.client(sender), "send_message", map[string]any{"actor": b.actor(), "capability": keyB, "to": a.name, "message_id": model.NewUUID(), "body": "held under either build"})
		if !result.IsError {
			t.Fatal("build change cleared a hold")
		}
	}
}
func TestAdmissionNormalFirstDeliveryClaimsKeyBeforeSecondSend(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("delivery-key", os.Getpid(), "")
	sender := w.chat("delivery-sender", normalDayOwner(t), "")
	key := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	peer := w.client(sender)
	first := normalDaySend(t, peer, sender, key, target.actor(), "first incoming before any key lookup")
	out := w.hook(target, "PostToolUse", "read_file", nil)
	if !strings.Contains(out, first.ID) {
		t.Fatal("first delivery missed ordinary hook")
	}
	claimed := normalDayKey(t, out)
	for _, to := range []string{target.actor(), target.name, "grok:" + target.name} {
		normalDaySend(t, peer, sender, key, to, "second incoming before any target authenticated call")
	}
	normalDayListed(t, peer, sender, key, target, false)
	w.chat("delivery-replacement", os.Getpid(), "")
	newKey, _ := normalDayDirectRepair(t, w, target)
	if claimed == newKey {
		t.Fatal("held repair did not rotate the key")
	}
	before := normalDayAdmissionFiles(t, w.state)
	wrong := normalDayCall(t, w.client(target), "list_agents", map[string]any{"actor": target.actor(), "capability": claimed})
	if !wrong.IsError {
		t.Fatal("old key authenticated after typed repair")
	}
	after := normalDayAdmissionFiles(t, w.state)
	if len(before) != len(after) {
		t.Fatal("wrong key changed private admission membership")
	}
	for path, raw := range before {
		if !bytes.Equal(raw, after[path]) {
			t.Fatal("wrong key changed admission evidence")
		}
	}
	held := normalDayCall(t, peer, "send_message", map[string]any{"actor": sender.actor(), "capability": key, "to": target.name, "message_id": model.NewUUID(), "body": "repair cannot clear hold"})
	if !held.IsError {
		t.Fatal("typed repair cleared held registration")
	}
	normalDayListed(t, peer, sender, key, target, true)
}
func normalDayAdmissionFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	result := map[string][]byte{}
	for _, sub := range []string{"admission/grok-v1", "transactions/grok-admission-v1"} {
		dir := filepath.Join(root, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			path := filepath.Join(dir, entry.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			result[path] = raw
		}
	}
	return result
}
