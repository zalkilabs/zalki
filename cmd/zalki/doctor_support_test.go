package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// supportLines runs the doctor's core checks over the four real adapters, each
// with a client program on the path, and returns the support line of each client.
func supportLines(t *testing.T, registry *agent.Registry, home string) map[string]string {
	t.Helper()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"claude", "codex", "agent", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho 1.0.0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	store, err := bus.NewStore(filepath.Join(home, "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	opts := stubOpts(t)
	opts.registry, opts.home = registry, home
	clientChecks := adapterSections(opts, report, map[string]any{}, nil, "")
	lines := map[string]string{}
	for _, check := range coreChecks(doctorFacts{report: report, clientChecks: clientChecks}) {
		if label, rest, found := strings.Cut(check.Name, ": reply: "); found && check.Status == checkOK {
			lines[label] = label + ": reply: " + rest
		}
	}
	return lines
}

// One line for each client that is found: reply, delivery to a busy chat, and
// what happens to an idle chat; the words come from the capabilities of the real adapters.
func TestDoctorSupportLinePerClient(t *testing.T) {
	home := configTestHome(t)
	lines := supportLines(t, adapters.Builtin(), home)
	for label, want := range map[string]string{
		"Claude":      "Claude: reply: yes; while busy: between tool calls; when idle: wakes the chat",
		"Codex":       "Codex: reply: yes; while busy: at the next turn; when idle: cannot wake the chat now",
		"Cursor":      "Cursor: reply: yes; while busy: at the chat's next step; when idle: wakes the chat only while its listener runs",
		"Antigravity": "Antigravity: reply: yes; while busy: at the chat's next step; when idle: wakes the chat only while its listener runs",
	} {
		if lines[label] != want {
			t.Errorf("%s: %q, want %q", label, lines[label], want)
		}
	}
	if len(lines) != 4 {
		t.Errorf("support lines: %v", lines)
	}
	for _, line := range lines {
		if strings.Contains(line, "hook") {
			t.Errorf("the word hook is in %q", line)
		}
	}
}

// Codex with its queue fallback turned on wakes an idle chat.
func TestDoctorSupportLineForCodexWithTheQueueFallback(t *testing.T) {
	home := configTestHome(t)
	lines := supportLines(t, adapters.BuiltinWithCodex(true, filepath.Join(home, "config.json"), ""), home)
	if want := "Codex: reply: yes; while busy: at the next turn; when idle: wakes the chat"; lines["Codex"] != want {
		t.Errorf("Codex: %q, want %q", lines["Codex"], want)
	}
}

// Antigravity without an allow rule for the Zalki tools cannot reply while headless: the line says so
// from the adapter's Check.Reply field, and the Check line keeps its own Fix text.
func TestDoctorSupportLineWhenAntigravityNeedsAPermissionRule(t *testing.T) {
	home := configTestHome(t)
	rules := filepath.Join(home, ".gemini", "config", "config.json")
	if err := os.MkdirAll(filepath.Dir(rules), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rules, []byte(`{"permissions":{"allow":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := supportLines(t, adapters.Builtin(), home)
	want := "Antigravity: reply: needs a permission rule; while busy: at the chat's next step; when idle: wakes the chat only while its listener runs"
	if lines["Antigravity"] != want {
		t.Errorf("Antigravity: %q, want %q", lines["Antigravity"], want)
	}
	if lines["Claude"] != "Claude: reply: yes; while busy: between tool calls; when idle: wakes the chat" {
		t.Errorf("another client changed: %q", lines["Claude"])
	}
}

// Antigravity can reply only when an allow rule covers reply_message: a rule for
// send_message alone, or for another Zalki tool, is not enough. The existing
// advice for an empty list stays, and its own line is the first check.
func TestDoctorSupportLineNeedsAReplyRuleNotOnlyASendRule(t *testing.T) {
	for name, test := range map[string]struct{ allow, reply string }{
		"send only":      {`["mcp(zalki/send_message)"]`, "needs a permission rule"},
		"another tool":   {`["mcp(zalki/list_agents)","mcp(zalki/send_message)"]`, "needs a permission rule"},
		"reply only":     {`["mcp(zalki/reply_message)"]`, "yes"},
		"send and reply": {`["mcp(zalki/send_message)","mcp(zalki/reply_message)"]`, "yes"},
		"every Zalki":    {`["mcp(zalki/*)"]`, "yes"},
		"every mcp tool": {`["mcp(*)"]`, "yes"},
		"a lookalike":    {`["mcp(zalki/reply_message_x)"]`, "needs a permission rule"},
		"another server": {`["mcp(other/reply_message)"]`, "needs a permission rule"},
		"unknown shape":  {`null`, "yes"},
	} {
		t.Run(name, func(t *testing.T) {
			home := configTestHome(t)
			rules := filepath.Join(home, ".gemini", "config", "config.json")
			if err := os.MkdirAll(filepath.Dir(rules), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(rules, []byte(`{"permissions":{"allow":`+test.allow+`}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			want := "Antigravity: reply: " + test.reply + "; while busy: at the chat's next step; when idle: wakes the chat only while its listener runs"
			if got := supportLines(t, adapters.Builtin(), home)["Antigravity"]; got != want {
				t.Errorf("Antigravity: %q, want %q", got, want)
			}
		})
	}
}

// doctor --json of the real program gives each client report its wake value,
// whether or not the client is installed.
func TestDoctorJSONHasTheWakeValueOfEachClient(t *testing.T) {
	binary := checkRealBinary(t)
	home := t.TempDir()
	raw, stderr, code := runInstalledBinary(t, binary, home, "doctor", "--json", "--state", filepath.Join(home, "state"), "--log-level", "off")
	if code != 0 {
		t.Fatalf("doctor --json exited %d: %s\n%s", code, stderr, raw)
	}
	var report struct {
		Agents []map[string]any `json:"agents"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatalf("invalid doctor JSON: %v\n%s", err, raw)
	}
	got := map[string]any{}
	for _, agent := range report.Agents {
		wake, present := agent["wake"]
		if !present {
			t.Fatalf("an agents row has no wake: %v", agent)
		}
		got[agent["kind"].(string)] = wake
	}
	for kind, want := range map[string]string{"claude": "ready", "codex": "unavailable", "cursor": "no listener", "antigravity": "no listener"} {
		if got[kind] != want {
			t.Errorf("%s wake = %v, want %q (all: %v)", kind, got[kind], want, got)
		}
	}
}

// The reply part reads the Reply field of a check, never its text.
func TestSupportLineReadsTheReplyFieldNotTheText(t *testing.T) {
	client := bus.AgentDiagnostic{Kind: "k", Label: "K", Found: true, Wake: model.WakeReady, Receive: model.ReceiveCapabilities{BusyDelivery: model.DeliveryBetweenTools}}
	words := []doctorCheck{{Kind: "k", Name: "K: no allow rule for the tools", Status: checkNote, Fix: "add a permission rule"}}
	if got, _ := supportCheck(client, repliesLimited(words, "k")); !strings.HasPrefix(got.Name, "K: reply: yes;") {
		t.Errorf("text alone changed the line: %q", got.Name)
	}
	words[0].Reply = true
	if got, _ := supportCheck(client, repliesLimited(words, "k")); !strings.HasPrefix(got.Name, "K: reply: needs a permission rule;") {
		t.Errorf("the Reply field did not change the line: %q", got.Name)
	}
	if repliesLimited(words, "other") {
		t.Error("a check of another client limited this client")
	}
}

// Every wake state and delivery timing has words; an unknown value is shown as plain text (no control characters reach the terminal).
func TestSupportWordsCoverTheValues(t *testing.T) {
	for state, want := range map[model.WakeState]string{
		model.WakeReady: "wakes the chat", model.WakeNoListener: "wakes the chat only while its listener runs",
		model.WakeUnavailable: "cannot wake the chat now", model.WakeNextHook: "waits for the chat's next step",
		"weird\x1bvalue": plainText("weird\x1bvalue"),
	} {
		if got := idleWords(state); got != want {
			t.Errorf("idleWords(%q) = %q, want %q", state, got, want)
		}
	}
	for timing, want := range map[model.DeliveryTiming]string{
		model.DeliveryBetweenTools: "between tool calls", model.DeliveryNextTurn: "at the next turn",
		model.DeliveryNextHook: "at the chat's next step", model.DeliveryNotification: "with a notification",
	} {
		if got := busyWords(timing); got != want {
			t.Errorf("busyWords(%q) = %q, want %q", timing, got, want)
		}
	}
}

// A client report with no delivery facts gets no support line, not a line with empty parts.
func TestNoSupportLineWithoutDeliveryFacts(t *testing.T) {
	if line, ok := supportCheck(bus.AgentDiagnostic{Kind: "k", Label: "K", Found: true}, false); ok {
		t.Fatalf("a line from nothing: %+v", line)
	}
}
