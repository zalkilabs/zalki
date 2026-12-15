package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

func listenerBoundaryOffer(t *testing.T, state, actor string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(actor))
	raw, err := os.ReadFile(filepath.Join(state, "listen-records", hex.EncodeToString(sum[:16])+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestBinaryGrokListenKeepsExactRefusalsAndOffer(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("listener-boundary", os.Getpid(), "")
	own := w.client(target)
	w.hook(target, "PostToolUse", "read_file", nil)
	if result := normalDayCall(t, own, "list_agents", map[string]any{}); result.IsError {
		t.Fatal("first lookup failed")
	}
	key := normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	code := grokApprovedCode(t, own, map[string]any{"actor": target.actor(), "capability": key})
	w.hook(target, "PostToolUse", "zalki__listen", nil)
	original := listenerBoundaryOffer(t, w.state, target.actor())
	other := w.chat("listener-no-offer", normalDayOwner(t), "")
	for _, test := range []struct {
		name string
		chat normalDayChat
		code string
	}{
		{"wrong code", target, model.NewUUID()},
		{"wrong conversation", other, code},
	} {
		t.Run(test.name, func(t *testing.T) {
			out, diagnostic, status := runWithEnvironment(t, w.binary, test.chat.env, "", "--state", w.state, "--log-level", "off", "grok-listen", test.code)
			if status != 1 || out != "Zalki refused to listen: the start code is wrong, was used or has expired.\n" {
				t.Fatalf("unexpected refusal: exit %d, %q", status, out)
			}
			if strings.Contains(out+diagnostic, code) {
				t.Fatal("refusal exposed the start code")
			}
			if !bytes.Equal(original, listenerBoundaryOffer(t, w.state, target.actor())) {
				t.Fatal("wrong code or conversation changed the original offer")
			}
		})
	}
	finishGrokListenerBoundary(t, w, target, code)
}

func finishGrokListenerBoundary(t *testing.T, w normalDayWorld, target normalDayChat, code string) {
	t.Helper()
	done, notice := w.helper(target, code)
	sum := sha256.Sum256([]byte(target.actor()))
	path := filepath.Join(w.state, "listen-records", hex.EncodeToString(sum[:16])+".json")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("positive arm did not consume the one-use offer", err)
	}
	w.hook(target, "Stop", "", nil)
	sender := w.chat("listener-boundary-sender", normalDayOwner(t), "")
	key := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	message := normalDaySend(t, w.client(sender), sender, key, target.actor(), "finish the boundary helper")
	normalDayWake(t, done, notice)
	raw, err := os.ReadFile(filepath.Join(w.state, "sessions", "grok_"+target.native+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var current model.Session
	if err := json.Unmarshal(raw, &current); err != nil {
		t.Fatal(err)
	}
	if current.Listener != nil {
		t.Fatal("normal helper exit left its persisted lease")
	}
	out, _, status := runWithEnvironment(t, w.binary, target.env, "", "--state", w.state, "--log-level", "off", "grok-listen", code)
	if status != 1 || out != "Zalki refused to listen: the start code is wrong, was used or has expired.\n" {
		t.Fatal("used code did not get the exact refusal", status, out)
	}
	if body := w.hook(target, "PostToolUse", "read_file", nil); strings.Count(body, "[zalki message "+message.ID+"]") != 1 {
		t.Fatal("helper exit lost or repeated its queued message")
	}
}

func TestBinaryAgyListenWrongConversationKeepsExactRefusal(t *testing.T) {
	w := newAgyWorld(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	a := chatUnder(ctx, t, w, copyAsAgy(t))
	original := listenerBoundaryOffer(t, w.state, "antigravity:"+agyTestChat)
	w.hook(t, a, "SessionStart", agyOtherChat)
	sum := sha256.Sum256([]byte("antigravity:" + agyOtherChat))
	if _, err := os.Lstat(filepath.Join(w.state, "listen-records", hex.EncodeToString(sum[:16])+".json")); !os.IsNotExist(err) {
		t.Fatal("SessionStart alone created an offer", err)
	}
	address := filepath.Join(t.TempDir(), "ls")
	env := w.shellEnv(a, address, agyToken)
	for i, value := range env {
		if strings.HasPrefix(value, "ANTIGRAVITY_CONVERSATION_ID=") {
			env[i] = "ANTIGRAVITY_CONVERSATION_ID=" + agyOtherChat
		}
	}
	result := w.start(t, a, env)
	if result.Code != 1 || result.Out != agyFailedLine+" "+agyReasonNoOffer+"\n" {
		t.Fatalf("unexpected wrong-conversation refusal: %+v", result)
	}
	if !bytes.Equal(original, listenerBoundaryOffer(t, w.state, "antigravity:"+agyTestChat)) {
		t.Fatal("wrong conversation changed the original chat's offer")
	}
	if sessionOf(t, w.state, agyOtherChat).Listener != nil {
		t.Fatal("wrong-conversation refusal left a lease")
	}
	agyWaitForNoHelper(t, w, agyOtherChat)
	started := w.start(t, a, w.shellEnv(a, address, agyToken))
	if started.Code != 0 || started.Out != agyReadyLine+"\n" {
		t.Fatalf("original chat could not use its preserved offer: %+v", started)
	}
	requireAgyLiveHelper(t, w, agyTestChat)
}
