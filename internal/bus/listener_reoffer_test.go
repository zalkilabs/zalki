package bus

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var (
	promptInput = agent.HookInput{Event: "UserPromptSubmit", Prompt: "List the files in this folder."}
	toolInput   = agent.HookInput{Event: "PostToolUse", Native: []byte(`{"tool_name":"read_file"}`)}
)

// issuedChat is a Grok chat with a start code that nobody has used.
func issuedChat(t *testing.T) (store Store, chat model.Session, key, code string) {
	t.Helper()
	store, chat, key = newListenerRegistration(t)
	service := Service{Store: store}
	if err := service.ObserveActivity(chat.ID, key); err != nil {
		t.Fatal(err)
	}
	return store, chat, key, listenerStartCode(t, store, chat.ID, key)
}

// expireStartCode makes the chat's offer pass its time, as after a long wait for an answer.
func expireStartCode(t *testing.T, store Store, chat model.Session) {
	t.Helper()
	offer, err := peekListenOffer(store, chat.ID)
	if err != nil {
		t.Fatal(err)
	}
	offer.ExpiresAt = time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano)
	plantOffer(t, store, chat.ID, offer)
}

// offersAfterATurn runs one prompt and two tool calls, and counts the offers of the setup.
func offersAfterATurn(t *testing.T, store Store, chat model.Session) int {
	t.Helper()
	runGrokRecoveryHook(t, store, chat, promptInput)
	offers := 0
	for range 2 {
		offers += strings.Count(runGrokRecoveryHook(t, store, chat, toolInput), "`listen`")
	}
	return offers
}

func cycleState(t *testing.T, store Store, chat model.Session) (phase string, reoffered bool) {
	t.Helper()
	var state struct {
		Phase     string `json:"phase"`
		Reoffered bool   `json:"reoffered"`
	}
	if err := json.Unmarshal(boundListenerCycle(store, mustSession(t, store, chat.ID)).State, &state); err != nil {
		t.Fatal(err)
	}
	return state.Phase, state.Reoffered
}

// A refused card that sends no interrupt looks like an expired code. The chat is offered the setup once
// more, and not again for the second code.
func TestAnExpiredStartCodeIsOfferedAgainOnceForTheChat(t *testing.T) {
	store, chat, key, _ := issuedChat(t)
	expireStartCode(t, store, chat)
	if out := runGrokRecoveryHook(t, store, chat, toolInput); strings.Contains(out, "`listen`") {
		t.Fatal("a tool call alone offered the setup")
	}
	if got := offersAfterATurn(t, store, chat); got != 1 {
		t.Fatalf("the new task gave %d offers, want 1", got)
	}
	if phase, reoffered := cycleState(t, store, chat); phase != "offered" || !reoffered {
		t.Fatalf("after the offer: %s, reoffered %v", phase, reoffered)
	}
	listenerStartCode(t, store, chat.ID, key)
	if phase, reoffered := cycleState(t, store, chat); phase != "code_issued" || !reoffered {
		t.Fatalf("after the second code: %s, reoffered %v", phase, reoffered)
	}
	expireStartCode(t, store, chat)
	for turn := range 3 {
		if got := offersAfterATurn(t, store, chat); got != 0 {
			t.Fatalf("turn %d offered the setup again", turn)
		}
	}
	if phase, _ := cycleState(t, store, chat); phase != "code_issued" {
		t.Fatalf("the phase moved to %s", phase)
	}
}

func TestTheSecondStartCodeIsUsableAfterTheOffer(t *testing.T) {
	store, chat, key, _ := issuedChat(t)
	expireStartCode(t, store, chat)
	if got := offersAfterATurn(t, store, chat); got != 1 {
		t.Fatalf("%d offers, want 1", got)
	}
	code := listenerStartCode(t, store, chat.ID, key)
	lease, err := listeners(store).acquireByNonce("grok", chat.NativeID, code)
	if err != nil {
		t.Fatal(err)
	}
	lease.Close(nil)
}

func TestAStartCodeThatIsMissingCountsAsExpired(t *testing.T) {
	store, chat, _, _ := issuedChat(t)
	if err := os.Remove(listenOfferPath(store.dir, chat.ID)); err != nil {
		t.Fatal(err)
	}
	if got := offersAfterATurn(t, store, chat); got != 1 {
		t.Fatalf("%d offers, want 1", got)
	}
}

func TestOtherStartsAreNotOfferedAgain(t *testing.T) {
	t.Run("start code still valid", func(t *testing.T) {
		store, chat, _, _ := issuedChat(t)
		if got := offersAfterATurn(t, store, chat); got != 0 {
			t.Fatal("a code that can still be used was replaced")
		}
	})
	t.Run("code taken by a helper", func(t *testing.T) {
		store, chat, _, code := issuedChat(t)
		lease, err := listeners(store).acquireByNonce("grok", chat.NativeID, code)
		if err != nil {
			t.Fatal(err)
		}
		defer lease.Close(nil)
		if got := offersAfterATurn(t, store, chat); got != 0 {
			t.Fatal("a chat with a helper was offered the setup")
		}
	})
	t.Run("refused with an interrupt", func(t *testing.T) {
		store, chat, _, _ := issuedChat(t)
		// The interrupt takes the start code away, so the offer looks expired to core.
		runGrokRecoveryHook(t, store, chat, agent.HookInput{Event: "Interrupt"})
		if got := offersAfterATurn(t, store, chat); got != 0 {
			t.Fatal("a refused setup was offered again")
		}
	})
}

func TestTheTypedConnectCommandGivesAChatItsOneMoreOffer(t *testing.T) {
	store, chat, key, _ := issuedChat(t)
	expireStartCode(t, store, chat)
	offersAfterATurn(t, store, chat)
	listenerStartCode(t, store, chat.ID, key)
	expireStartCode(t, store, chat)
	if got := offersAfterATurn(t, store, chat); got != 0 {
		t.Fatal("the second expired code was offered")
	}
	runGrokRecoveryHook(t, store, chat, agent.HookInput{Event: "UserPromptSubmit", Prompt: "/zalki-connect"})
	out := runGrokRecoveryHook(t, store, chat, agent.HookInput{Event: "PostToolUse", Native: []byte(`{"tool_name":"zalki__connect"}`)})
	if !regexp.MustCompile(`grok-listen [0-9a-f-]{36}\b`).MatchString(out) {
		t.Fatal("the typed command gave no start code")
	}
	if _, reoffered := cycleState(t, store, chat); reoffered {
		t.Fatal("the typed command kept the mark")
	}
	expireStartCode(t, store, chat)
	if got := offersAfterATurn(t, store, chat); got != 1 {
		t.Fatalf("%d offers after the typed command, want 1", got)
	}
}

func TestTheViewSaysWhenAStartCodeCanNoLongerBeUsed(t *testing.T) {
	expired := func(t *testing.T, store Store, chat model.Session) bool {
		t.Helper()
		return listenerView(store, mustSession(t, store, chat.ID)).ListenerStartExpired
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, store Store, chat model.Session, code string)
		want   bool
	}{
		{"valid", func(*testing.T, Store, model.Session, string) {}, false},
		{"past its time", func(t *testing.T, store Store, chat model.Session, _ string) {
			t.Helper()
			expireStartCode(t, store, chat)
		}, true},
		{"missing", func(t *testing.T, store Store, chat model.Session, _ string) {
			t.Helper()
			if err := os.Remove(listenOfferPath(store.dir, chat.ID)); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"for another code", func(t *testing.T, store Store, chat model.Session, _ string) {
			t.Helper()
			offer, err := peekListenOffer(store, chat.ID)
			if err != nil {
				t.Fatal(err)
			}
			offer.SecretHash = nonceHash(newID())
			plantOffer(t, store, chat.ID, offer)
		}, true},
		{"not readable", func(t *testing.T, store Store, chat model.Session, _ string) {
			t.Helper()
			if err := os.WriteFile(listenOfferPath(store.dir, chat.ID), []byte("not json\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"taken by a helper", func(t *testing.T, store Store, chat model.Session, code string) {
			t.Helper()
			lease, err := listeners(store).acquireByNonce("grok", chat.NativeID, code)
			if err != nil {
				t.Fatal(err)
			}
			lease.Close(nil)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			store, chat, _, code := issuedChat(t)
			c.change(t, store, chat, code)
			if got := expired(t, store, chat); got != c.want {
				t.Fatalf("expired = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("no code issued", func(t *testing.T) {
		store, chat, _ := newListenerRegistration(t)
		if expired(t, store, chat) {
			t.Fatal("a chat with no code was expired")
		}
	})
}
