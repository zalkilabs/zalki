package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/mcpserver"
	"github.com/zalkilabs/zalki/internal/model"
)

const normalDayRefusal = "The chat is not available now. Try again after it is used."

type normalDayWorld struct {
	t                   *testing.T
	binary, home, state string
	env                 []string
}
type normalDayChat struct {
	native, name, binary string
	env                  []string
}

func newNormalDayWorld(t *testing.T) normalDayWorld {
	t.Helper()
	binary, home, state, env := grokInstalledHome(t)
	return normalDayWorld{t, binary, home, state, env}
}
func (w normalDayWorld) chat(name string, pid int, binary string) normalDayChat {
	w.t.Helper()
	if binary == "" {
		binary = w.binary
	}
	native := model.NewUUID()
	writeGrokFixtureRow(w.t, filepath.Join(w.home, ".grok"), native, pid)
	env := append([]string{"GROK_HOME=" + filepath.Join(w.home, ".grok"), "GROK_SESSION_ID=" + native}, w.env...)
	chat := normalDayChat{native, name, binary, env}
	w.hook(chat, "SessionStart", "", map[string]any{"source": "new", "session_title": name})
	return chat
}
func (c normalDayChat) actor() string { return "grok:" + c.native }
func (w normalDayWorld) hook(c normalDayChat, event, tool string, fields map[string]any) string {
	w.t.Helper()
	input := map[string]any{"hook_event_name": event, "session_id": c.native, "cwd": "/workspace", "tool_name": tool}
	for k, v := range fields {
		input[k] = v
	}
	raw, err := json.Marshal(input)
	if err != nil {
		w.t.Fatal(err)
	}
	env := append([]string{"GROK_HOOK_EVENT=" + strings.ToLower(event)}, c.env...)
	out, diagnostic, code := runWithEnvironment(w.t, c.binary, env, string(raw), "--state", w.state, "--log-level", "off", "hook", "--agent", "grok")
	if code != 0 {
		w.t.Fatalf("normal-day hook %s failed: exit=%d %s", event, code, diagnostic)
	}
	return out
}
func (w normalDayWorld) client(c normalDayChat) *mcp.ClientSession {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), c.binary, "--state", w.state, "--log-level", "off", "mcp", "--client", "grok")
	cmd.Env = c.env
	client, err := mcp.NewClient(&mcp.Implementation{Name: "normal-day-fixture", Version: "1"}, nil).Connect(w.t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = client.Close() })
	return client
}
func normalDayKey(t *testing.T, text string) string {
	t.Helper()
	match := regexp.MustCompile(`(?:private key|private capability) is ([0-9a-f-]{72})`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("actual hook did not supply the claimed key")
	}
	return match[1]
}
func normalDayCode(t *testing.T, text string) string {
	t.Helper()
	match := regexp.MustCompile(`grok-listen ([0-9a-f-]{36})`).FindStringSubmatch(text)
	if match == nil {
		t.Fatal("typed repair did not supply its direct start code")
	}
	return match[1]
}
func normalDayCall(t *testing.T, client *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(tool, err)
	}
	return result
}
func normalDayReceipt(t *testing.T, result *mcp.CallToolResult) mcpserver.DeliveryReceipt {
	t.Helper()
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out mcpserver.Output[mcpserver.DeliveryReceipt]
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if result.IsError || out.Error != nil || out.Data.ID == "" {
		t.Fatalf("normal-day operation refused: %+v", out.Error)
	}
	return out.Data
}
func normalDaySend(t *testing.T, client *mcp.ClientSession, c normalDayChat, key, to, body string) mcpserver.DeliveryReceipt {
	t.Helper()
	return normalDayReceipt(t, normalDayCall(t, client, "send_message", map[string]any{"actor": c.actor(), "capability": key, "to": to, "message_id": model.NewUUID(), "body": body}))
}
func normalDayListed(t *testing.T, client *mcp.ClientSession, caller normalDayChat, key string, target normalDayChat, held bool) {
	t.Helper()
	result := normalDayCall(t, client, "list_agents", map[string]any{"actor": caller.actor(), "capability": key, "include_idle": true})
	if result.IsError {
		t.Fatal("normal-day roster failed")
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	for _, row := range out.Data {
		if row["id"] != target.actor() {
			continue
		}
		value, present := row["unavailable"]
		if held && value != true || !held && present {
			t.Fatalf("unexpected unavailable marker: present=%t value=%v held=%t", present, value, held)
		}
		return
	}
	t.Fatal("normal-day target was not discovered")
}
func normalDayOwner(t *testing.T) int {
	t.Helper()
	child := exec.CommandContext(t.Context(), "/bin/sleep", "120")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	return child.Process.Pid
}
func (w normalDayWorld) helper(c normalDayChat, code string) (<-chan struct{}, *bytes.Buffer) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(w.t.Context())
	cmd := exec.CommandContext(ctx, c.binary, "--state", w.state, "--log-level", "off", "grok-listen", code)
	cmd.Env = c.env
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	w.t.Cleanup(func() { cancel(); <-done })
	store := bus.StoreAt(w.state, bus.WithRegistry(adapters.Builtin()))
	waitForGrokIdle(w.t, ctx, store, c.actor(), done)
	return done, &out
}
func normalDayWake(t *testing.T, done <-chan struct{}, out *bytes.Buffer) {
	t.Helper()
	select {
	case <-done:
		if !strings.Contains(out.String(), "A Zalki message is waiting.") {
			t.Fatal("actual helper did not emit its wake notice")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("normal-day helper did not wake")
	}
}
func TestAdmissionNormalDayThroughBinaryAndMCP(t *testing.T) {
	w := newNormalDayWorld(t)
	target := w.chat("normal-a", os.Getpid(), "")
	sender := w.chat("normal-sender", normalDayOwner(t), "")
	senderKey := normalDayKey(t, w.hook(sender, "PostToolUse", "zalki__list_agents", nil))
	peer := w.client(sender)
	own := w.client(target)
	// The first ordinary tool only offers setup. A keyless lookup then claims
	// K1; no authenticated target call may hide availability after that claim.
	w.hook(target, "PostToolUse", "read_file", nil)
	normalDayCall(t, own, "list_agents", map[string]any{})
	normalDayKey(t, w.hook(target, "PostToolUse", "zalki__list_agents", nil))
	w.hook(target, "PostToolUseFailure", "zalki__listen", nil)
	first := normalDaySend(t, peer, sender, senderKey, target.actor(), "after first key before own authenticated tool")
	if !strings.Contains(w.hook(target, "PostToolUse", "read_file", nil), first.ID) {
		t.Fatal("declined setup lost accepted work")
	}
	normalDayListed(t, peer, sender, senderKey, target, false)
	key, code := normalDayDirectRepair(t, w, target)
	done, notice := w.helper(target, code)
	w.hook(target, "Stop", "", nil)
	first = normalDaySend(t, peer, sender, senderKey, target.name, "wake by native name")
	normalDayWake(t, done, notice)
	normalDayListed(t, peer, sender, senderKey, target, false)
	if !strings.Contains(w.hook(target, "PostToolUse", "read_file", nil), first.ID) {
		t.Fatal("named wake body missed the actual chat")
	}
	normalDayReceipt(t, normalDayCall(t, own, "reply_message", map[string]any{"actor": target.actor(), "capability": key, "message_id": first.ID, "body": "first reply"}))
	second := normalDaySend(t, peer, sender, senderKey, "grok:"+target.name, "second request")
	if !strings.Contains(w.hook(target, "PostToolUse", "read_file", nil), second.ID) {
		t.Fatal("second body missed the chat")
	}
	normalDayClearAndResume(t, w, target, sender, key, senderKey, peer, own)
}

// The code is returned alongside the key by a PUBLIC typed repair. Parsing it
// never calls ObserveActivity or authenticates an MCP request.
func normalDayDirectRepair(t *testing.T, w normalDayWorld, c normalDayChat) (string, string) {
	t.Helper()
	w.hook(c, "UserPromptSubmit", "", map[string]any{"prompt": "/zalki-connect"})
	out := w.hook(c, "PostToolUse", "zalki__connect", nil)
	return normalDayKey(t, out), normalDayCode(t, out)
}
func normalDayClearAndResume(t *testing.T, w normalDayWorld, target, sender normalDayChat, key, senderKey string, peer, own *mcp.ClientSession) {
	t.Helper()
	w.chat("normal-b", os.Getpid(), "") // /clear adds a new native ID, with no end.
	held := normalDayCall(t, peer, "send_message", map[string]any{"actor": sender.actor(), "capability": senderKey, "to": target.name, "message_id": model.NewUUID(), "body": "must refuse after clear"})
	if !held.IsError {
		t.Fatal("old named chat accepted after clear")
	}
	raw, _ := json.Marshal(held.StructuredContent)
	if !bytes.Contains(raw, []byte(normalDayRefusal)) {
		t.Fatal("wrong clear refusal")
	}
	normalDayListed(t, peer, sender, senderKey, target, true)
	normalDayCall(t, own, "list_agents", map[string]any{"actor": target.actor(), "capability": key})
	resumed := normalDaySend(t, peer, sender, senderKey, target.name, "exact old chat used again")
	if !strings.Contains(w.hook(target, "PostToolUse", "read_file", nil), resumed.ID) {
		t.Fatal("exact use did not restore ordinary delivery")
	}
	w.hook(target, "SessionEnd", "", nil)
	writeGrokFixtureRow(t, filepath.Join(w.home, ".grok"), target.native, normalDayOwner(t))
	w.hook(target, "SessionStart", "", map[string]any{"source": "load", "session_title": target.name})
	last := normalDaySend(t, peer, sender, senderKey, target.name, "after close and resume in another process")
	if !strings.Contains(w.hook(target, "PostToolUse", "read_file", nil), last.ID) {
		t.Fatal("resumed registration missed its message")
	}
	old := normalDayCall(t, own, "send_message", map[string]any{"actor": target.actor(), "capability": key, "to": sender.actor(), "message_id": model.NewUUID(), "body": "old generation key"})
	if !old.IsError {
		t.Fatal("old generation credential remained usable")
	}
}
