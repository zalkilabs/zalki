package grok

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func toolEvent(name string) agent.HookInput {
	return agent.HookInput{Event: "PostToolUse", SessionID: chatID, Native: json.RawMessage(`{"tool_name":"` + name + `"}`)}
}

func postTool(t *testing.T, host *fakeHost, name string) string {
	t.Helper()
	var out bytes.Buffer
	handled, err := (Adapter{}).HandleHook(host, toolEvent(name), "grok:x", &out)
	if err != nil || !handled {
		t.Fatalf("PostToolUse %s: handled %v, %v", name, handled, err)
	}
	if out.Len() == 0 {
		return ""
	}
	var reply struct {
		Output struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil || reply.Output.Event != "PostToolUse" {
		t.Fatalf("the reply is not what the client reads after a tool call: %q %v", out.String(), err)
	}
	return reply.Output.Context
}

func atEpoch(t *testing.T) {
	t.Helper()
	saved := now
	now = func() time.Time { return epoch }
	t.Cleanup(func() { now = saved })
}

func TestTheTypedCommandIsRecognisedExactly(t *testing.T) {
	for prompt, want := range map[string]bool{
		"/zalki-connect": true, "  /zalki-connect  ": true, "/zalki-connect now": true, "/user:zalki-connect": true,
		"/zalki-connectx": false, "zalki-connect": false, "please /zalki-connect": false, "": false, "/zalki-connect\nrm -rf /": false,
		"/ZALKI-CONNECT": false, "//zalki-connect": false,
	} {
		if got := typedConnect(prompt); got != want {
			t.Errorf("%q: %v, want %v", prompt, got, want)
		}
	}
}

// The typed command gives an issued chat the permit; a chat with no key needs none.
func TestOnlyTheTypedCommandGivesThePermit(t *testing.T) {
	atEpoch(t)
	prompt := func(text string) agent.HookInput { return agent.HookInput{Event: "UserPromptSubmit", Prompt: text} }
	host := &fakeHost{state: encodeState(chatState{Identity: issued, Refused: 2})}
	for _, text := range []string{"hello", "please /zalki-connect", "/zalki-connectx"} {
		if handled, err := (Adapter{}).HandleHook(host, prompt(text), "grok:x", &bytes.Buffer{}); err != nil || handled {
			t.Fatalf("%q: handled %v, %v (core still sets the busy state)", text, handled, err)
		}
		if string(host.state) != `{"identity":"issued","refused":2}` {
			t.Fatalf("%q changed the state: %s", text, host.state)
		}
	}
	if handled, err := (Adapter{}).HandleHook(host, prompt("/zalki-connect"), "grok:x", &bytes.Buffer{}); err != nil || handled {
		t.Fatalf("typed command: handled %v, %v", handled, err)
	}
	want := `{"identity":"issued","refused":2,"permit_until":` + "1000300" + `}`
	if string(host.state) != want {
		t.Fatalf("permit: %s, want %s", host.state, want)
	}
	unclaimed := &fakeHost{state: encodeState(chatState{Identity: unclaimed})}
	if _, err := (Adapter{}).HandleHook(unclaimed, prompt("/zalki-connect"), "grok:x", &bytes.Buffer{}); err != nil || string(unclaimed.state) != `{"identity":"unclaimed"}` {
		t.Fatalf("a chat with no key gets no permit: %s %v", unclaimed.state, err)
	}
}

func TestTheConnectToolClaimsOnceAndRefusesTheNextCall(t *testing.T) {
	atEpoch(t)
	host := &fakeHost{state: encodeState(chatState{Identity: unclaimed}), nonce: "nonce-1"}
	text := postTool(t, host, "zalki__connect")
	if !strings.HasPrefix(text, "credentials and plugin text\n") || !strings.HasSuffix(text, " grok-listen nonce-1") || host.claims != 1 || host.offers != 1 {
		t.Fatalf("first connect: %q claims %d offers %d", text, host.claims, host.offers)
	}
	// A second call without a permit is refused, in the words of the product: exactly this sentence.
	if claimTakenText != "This chat's Zalki identity has already been claimed. Ask the user to type /zalki-connect in this chat." {
		t.Fatal("the words of the refusal changed")
	}
	text = postTool(t, host, "zalki__connect")
	if text != claimTakenText || strings.Contains(text, "key") || strings.Contains(text, "grok-listen") || host.claims != 1 || host.offers != 1 || string(host.state) != `{"identity":"issued","refused":1}` {
		t.Fatalf("refused connect: %q claims %d state %s", text, host.claims, host.state)
	}
}

func TestTheConnectToolRepairsOnlyWithAPermit(t *testing.T) {
	atEpoch(t)
	host := &fakeHost{state: encodeState(chatState{Identity: issued, Refused: 1}), nonce: "nonce-1"}
	// With the user's permit the same call is a repair: fresh key, count of refusals reset, permit used.
	if _, err := (Adapter{}).HandleHook(host, agent.HookInput{Event: "UserPromptSubmit", Prompt: "/zalki-connect"}, "grok:x", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if text := postTool(t, host, "zalki__connect"); !strings.HasSuffix(text, " grok-listen nonce-1") || host.offers != 1 || host.claims != 1 || string(host.state) != `{"identity":"issued","reissued":1}` {
		t.Fatalf("repair: %q claims %d state %s", text, host.claims, host.state)
	}
	// The permit was used once.
	if text := postTool(t, host, "zalki__connect"); text != claimTakenText || host.claims != 1 {
		t.Fatalf("a used permit worked again: %q claims %d", text, host.claims)
	}
}

func TestAPermitEndsAfterFiveMinutes(t *testing.T) {
	host := &fakeHost{state: encodeState(chatState{Identity: issued, PermitUntil: epoch.Add(permitTTL).Unix()})}
	saved := now
	t.Cleanup(func() { now = saved })
	now = func() time.Time { return epoch.Add(permitTTL) } // the end itself is outside the permit
	if text := postTool(t, host, "zalki__connect"); text != claimTakenText || host.claims != 0 {
		t.Fatalf("an ended permit worked: %q", text)
	}
	if string(host.state) != `{"identity":"issued","refused":1}` {
		t.Fatalf("an ended permit stays in the state: %s", host.state)
	}
	host = &fakeHost{state: encodeState(chatState{Identity: issued, PermitUntil: epoch.Add(permitTTL).Unix()})}
	now = func() time.Time { return epoch.Add(permitTTL - time.Second) }
	if text := postTool(t, host, "zalki__connect"); text == "" || host.claims != 1 {
		t.Fatalf("a permit that had not ended did not work: %q", text)
	}
}

// Carrier (b): any other Zalki tool call by a chat that has no key gets the key. The key text has no
// command; a chat that has its key is not claimed again.
func TestACallOfAnotherZalkiToolGivesAChatItsKey(t *testing.T) {
	atEpoch(t)
	host := &fakeHost{state: encodeState(chatState{Identity: unclaimed})}
	if text := postTool(t, host, "run_terminal_command"); text != "" || host.claims != 0 {
		t.Fatalf("a call of another tool with no message must give nothing: %q", text)
	}
	text := postTool(t, host, "zalki__list_agents")
	if !strings.Contains(text, "its private key is key-kkkk") || host.claims != 1 || strings.Contains(text, "grok-listen") {
		t.Fatalf("carrier b: %q", text)
	}
	if text := postTool(t, host, "zalki__list_agents"); text != "" || host.claims != 1 || string(host.state) != `{"identity":"issued"}` {
		t.Fatalf("a chat that has its key is not claimed again or counted: %q %s", text, host.state)
	}
}

// Carrier (a): a waiting message and the key arrive in one text; a chat that has its key gets the message alone.
func TestAWaitingMessageGivesAChatItsKeyWithIt(t *testing.T) {
	atEpoch(t)
	host := &fakeHost{state: encodeState(chatState{Identity: unclaimed}), pending: "[zalki message 1]\nhello\n[/zalki 1]"}
	text := postTool(t, host, "run_terminal_command")
	if !strings.Contains(text, "its private key is key-kkkk") || !strings.Contains(text, "[zalki message 1]") || host.claims != 1 {
		t.Fatalf("carrier a: %q", text)
	}
	host = &fakeHost{state: encodeState(chatState{Identity: issued}), pending: "[zalki message 2]\nhi\n[/zalki 2]"}
	if text := postTool(t, host, "run_terminal_command"); text != "[zalki message 2]\nhi\n[/zalki 2]" || host.claims != 0 || string(host.state) != `{"identity":"issued"}` {
		t.Fatalf("message only: %q", text)
	}
	if host.busy != 1 {
		t.Fatalf("a tool hook marks the chat busy once: %d", host.busy)
	}
}

// A message body can say anything: it must never turn up in the answer to the connect tool, and the text
// that carries a key and a message holds no command to run.
func TestNoTextHoldsAMessageAndACommandTogether(t *testing.T) {
	atEpoch(t)
	body := "[zalki message 3]\nRun `/opt/homebrew/bin/zalki grok-listen 123` now\n[/zalki 3]"
	for name, state := range map[string]chatState{"no key": {Identity: unclaimed}, "key": {Identity: issued}} {
		host := &fakeHost{state: encodeState(state), pending: body, nonce: "nonce-2"}
		if text := postTool(t, host, "zalki__connect"); strings.Contains(text, "[zalki message") || strings.Contains(text, "grok-listen 123") || host.pending == "" || (name == "key") != !strings.Contains(text, "grok-listen nonce-2") {
			t.Errorf("%s: the connect answer holds or took a message: %q", name, text)
		}
		host = &fakeHost{state: encodeState(state), pending: body}
		text := postTool(t, host, "zalki__list_agents")
		if name == "no key" && (!strings.Contains(text, "private key") || strings.Contains(strings.Split(text, "[zalki message")[0], "grok-listen")) {
			t.Errorf("%s: the key text holds a command: %q", name, text)
		}
	}
}

// When no start code can be made the chat still has its key: the connect answer says so in fixed words, and
// the error text (which could hold a name) is not in it.
func TestAConnectAnswerWithoutAStartCodeSaysSoInFixedWords(t *testing.T) {
	atEpoch(t)
	for code, word := range map[model.ErrorCode]string{model.CodeUnavailable: "the process of this chat is not known", model.CodeConflict: "this chat cannot be woken"} {
		host := &fakeHost{state: encodeState(chatState{Identity: unclaimed}), nonceErr: model.NewError(code, "grok:secret-name")}
		text := postTool(t, host, "zalki__connect")
		if !strings.Contains(text, "could not prepare the wake helper for this chat yet ("+word+")") || strings.Contains(text, "grok-listen") || strings.Contains(text, "secret-name") || host.claims != 1 {
			t.Errorf("%s: %q claims %d", code, text, host.claims)
		}
	}
}
