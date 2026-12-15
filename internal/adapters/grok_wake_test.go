package adapters_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

var startCodeInText = regexp.MustCompile(`grok-listen ([0-9a-f-]{36})\b`)

type lockedBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}
func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.data.String() }

// wakeBed is a store with one Grok Build chat, a peer that sends to it, and the helper command as the chat runs it.
type wakeBed struct {
	t               *testing.T
	store           bus.Store
	service         *bus.Service
	peerID, peerKey string
	chat            string
}

func newWakeBed(t *testing.T, chats ...string) *wakeBed {
	t.Helper()
	grokHome(t, chats...)
	store := grokTestStore(t)
	peer, peerKey, err := registerGrokFixturePeer(t, store, "22222222-3333-4444-8555-666666666666")
	if err != nil {
		t.Fatal(err)
	}
	return &wakeBed{t: t, store: store, service: &bus.Service{Store: store}, peerID: peer.ID, peerKey: peerKey, chat: "grok:" + grokChat}
}

// connect is the model's call of the connect tool in the chat; it returns the text that arrives with the result.
func (b *wakeBed) connect() string {
	b.t.Helper()
	return grokEvent(b.t, b.store, grokChat, "PostToolUse", map[string]any{"tool_name": "zalki__connect"})
}

// keyAndCode takes the key and the start code out of a connect answer.
func (b *wakeBed) keyAndCode(answer string) (key, code string) {
	b.t.Helper()
	k, c := keyInText.FindStringSubmatch(answer), startCodeInText.FindStringSubmatch(answer)
	if k == nil || c == nil {
		b.t.Fatalf("the connect answer holds no key and start code: %q", answer)
	}
	return k[1], c[1]
}

func (b *wakeBed) send(body string) model.Message {
	b.t.Helper()
	msg, err := b.service.Send(context.Background(), bus.SendRequest{Actor: b.peerID, Capability: b.peerKey, To: b.chat, MessageID: model.NewUUID(), Body: body})
	if err != nil {
		b.t.Fatal(err)
	}
	return msg
}

type helper struct {
	out    *lockedBuffer
	done   chan error
	cancel context.CancelFunc
}

// start runs the wake helper command of the chat with a start code.
func (b *wakeBed) start(startCode string) helper {
	acquire := func(id, code string) (agent.ListenerHandle, error) {
		lease, err := adapterListenerService(b.store).AcquireListenerLeaseByNonce("grok", id, code)
		if err != nil {
			return nil, err
		}
		return lease, nil
	}
	ctx, cancel := context.WithCancel(b.t.Context())
	h := helper{&lockedBuffer{}, make(chan error, 1), cancel}
	go func() {
		h.done <- grok.New().Listen(ctx, acquire, strings.TrimPrefix(b.chat, "grok:"), startCode, h.out)
	}()
	b.t.Cleanup(cancel)
	return h
}

func (b *wakeBed) waitRunning(h helper) {
	b.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if listenerHealth(b.t, b.store, b.chat) == "running" {
			return
		}
		select {
		case err := <-h.done:
			if errors.Is(err, os.ErrPermission) {
				b.t.Skipf("the test cannot bind its private socket: %v", err)
			}
			b.t.Fatalf("the helper ended before it armed: %v", err)
		default:
		}
	}
	b.t.Fatal("the helper did not arm")
}

// end waits for the helper to end and returns what it printed.
func (b *wakeBed) end(h helper, who string) string {
	b.t.Helper()
	select {
	case err := <-h.done:
		if err != nil {
			b.t.Fatalf("%s ended with %v", who, err)
		}
	case <-time.After(10 * time.Second):
		b.t.Fatalf("%s did not end", who)
	}
	return h.out.String()
}

// The whole way of the wake: the connect answer gives the key and one command with a start code; a wrong
// code takes nothing; the helper with the right code wakes the chat once for a message and ends with one fixed
// line; the code works once; the chat gets the next code with its key (the listen tool) and starts again.
func TestAHelperWithTheStartCodeWakesTheChatOnceAndTheNextCodeNeedsTheKey(t *testing.T) {
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", map[string]any{"source": "new"})
	answer := bed.connect()
	key, code := bed.keyAndCode(answer)
	if strings.Count(answer, "grok-listen") != 1 {
		t.Fatalf("the connect answer must hold one command: %q", answer)
	}
	if _, err := adapterListenerService(bed.store).AcquireListenerLeaseByNonce("grok", grokChat, "00000000-0000-4000-8000-000000000000"); err == nil {
		t.Fatal("a wrong start code gave a lease")
	}
	h := bed.start(code)
	bed.waitRunning(h)
	if d := listenerDiagnostic(t, bed.store, bed.chat); !d.Receive.IdleWake || d.Receive.Delivery != "native_background_shell_exit" {
		t.Fatalf("a running helper shows idle_wake=%t delivery=%q", d.Receive.IdleWake, d.Receive.Delivery)
	}
	// A second helper with the same code is refused: the code was used.
	if _, err := adapterListenerService(bed.store).AcquireListenerLeaseByNonce("grok", grokChat, code); err == nil {
		t.Fatal("a used start code gave a second lease")
	}
	message := bed.send("wake up")
	out := bed.end(h, "the helper")
	if out != "A Zalki message is waiting. Read your messages with `list_messages` first. Reply to messages that need an answer and acknowledge the others before listening again.\n" {
		t.Fatalf("the helper printed %q", out)
	}
	if strings.Contains(out, "wake up") || strings.Contains(out, key) || strings.Contains(out, code) {
		t.Fatal("the helper line holds a message, the key or the code")
	}
	if _, err := bed.service.IssueListenNonce(bed.chat, key); err == nil {
		t.Fatal("re-arm was available before handling the wake message")
	}
	if _, err := bed.service.Reply(t.Context(), bus.ReplyRequest{Actor: bed.chat, Capability: key, MessageID: message.ID, Body: "awake"}); err != nil {
		t.Fatal(err)
	}
	checkTheNextCodeNeedsTheKey(t, bed, key)
}

// After the helper ended the chat shows no helper, and only its key makes the next code.
func checkTheNextCodeNeedsTheKey(t *testing.T, bed *wakeBed, key string) {
	t.Helper()
	if health := listenerHealth(t, bed.store, bed.chat); health != "not_armed" {
		t.Fatalf("a helper that ended must show not_armed, shows %q", health)
	}
	if _, err := adapterListenerService(bed.store).IssueListenNonce(bed.chat, strings.Repeat("0", 72)); err == nil {
		t.Fatal("a wrong key got a start code")
	}
	if health := listenerHealth(t, bed.store, bed.chat); health == "running" {
		t.Fatal("a code without a helper shows a running helper")
	}
	next, err := adapterListenerService(bed.store).IssueListenNonce(bed.chat, key)
	if err != nil {
		t.Fatal(err)
	}
	second := bed.start(next)
	bed.waitRunning(second)
	second.cancel()
	if err := <-second.done; err != nil {
		t.Fatalf("the second helper ended with %v after it was cancelled", err)
	}
}

func listenerHealth(t *testing.T, store bus.Store, id string) string {
	t.Helper()
	return listenerDiagnostic(t, store, id).ListenerHealth
}

func listenerDiagnostic(t *testing.T, store bus.Store, id string) model.SessionDiagnostic {
	t.Helper()
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range report.Sessions {
		if session.ID == id {
			return session
		}
	}
	t.Fatalf("no diagnostic for %s", id)
	return model.SessionDiagnostic{}
}

func TestDoctorShowsNextHookWhileTheGrokHelperCloses(t *testing.T) {
	b := newWakeBed(t, grokChat)
	grokEvent(t, b.store, grokChat, "SessionStart", nil)
	_, _, finish := b.messageWhileHelperCloses(b.firstKey())
	defer finish()

	d := listenerDiagnostic(t, b.store, b.chat)
	if d.ListenerHealth != "stale" || d.TransportHealth != "deferred" || d.Receive.IdleWake || d.Receive.Delivery != "next_hook" {
		t.Errorf("closing helper: listener=%q transport=%q idle_wake=%t delivery=%q",
			d.ListenerHealth, d.TransportHealth, d.Receive.IdleWake, d.Receive.Delivery)
	}
}

// A connect call with no permit, and the permit of another chat, leave a running helper and its key alone.
func checkNoPermitChangesNothing(t *testing.T, bed *wakeBed, other string) {
	t.Helper()
	refused := bed.connect()
	if keyInText.MatchString(refused) || startCodeInText.MatchString(refused) || listenerHealth(t, bed.store, bed.chat) != "running" {
		t.Fatalf("a connect with no permit changed something: %q", refused)
	}
	grokEvent(t, bed.store, other, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
	if again := bed.connect(); keyInText.MatchString(again) || listenerHealth(t, bed.store, bed.chat) != "running" {
		t.Fatalf("another chat's permit worked here: %q", again)
	}
}

// The typed command while a helper runs: a plain connect leaves the helper alone; the repair after the typed
// command replaces the key, takes the lease away, and the old helper ends with its fixed line and wakes
// nothing; the helper of the new start code takes over and is the one that wakes the chat. Another chat's
// permit does nothing for this chat.
func TestTheTypedCommandReplacesARunningHelperAndOnlyTheNewOneWakesTheChat(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	bed := newWakeBed(t, grokChat, other)
	for _, id := range []string{grokChat, other} {
		grokEvent(t, bed.store, id, "SessionStart", map[string]any{"source": "new"})
	}
	oldKey, oldCode := bed.keyAndCode(bed.connect())
	first := bed.start(oldCode)
	bed.waitRunning(first)
	checkNoPermitChangesNothing(t, bed, other)
	// The typed command, then connect: a new key and a new code; the old key is void.
	grokEvent(t, bed.store, grokChat, "UserPromptSubmit", map[string]any{"prompt": "/zalki-connect"})
	newKey, newCode := bed.keyAndCode(bed.connect())
	if newKey == oldKey || newCode == oldCode {
		t.Fatal("the repair did not give a new key and a new code")
	}
	if _, err := adapterListenerService(bed.store).IssueListenNonce(bed.chat, oldKey); err == nil {
		t.Fatal("the old key still works")
	}
	requireHeldGrokSendWithoutWrites(t, bed)
	useGrokChatThroughMCP(t, bed, newKey)
	// A message that comes before the old helper looks again is not delivered by it.
	bed.send("after the repair")
	if got := bed.end(first, "the old helper"); got != "Zalki ended this wake helper because its lease is no longer active.\n" {
		t.Fatalf("the old helper printed %q", got)
	}
	// The takeover is counted and shows in the doctor line of the chat until the new helper runs.
	if state := string(adapterTestSession(t, bed.store, bed.chat).AdapterState); !strings.Contains(state, `"takeovers":1`) || !strings.Contains(state, `"reissued":1`) {
		t.Fatalf("the takeover was not counted: %s", state)
	}
	// The new helper takes the chat, and it is the one that wakes the chat for the waiting message.
	second := bed.start(newCode)
	bed.waitRunning(second)
	bed.send("for the new helper")
	if got := bed.end(second, "the new helper"); !strings.HasPrefix(got, "A Zalki message is waiting.") {
		t.Fatalf("the new helper printed %q", got)
	}
	// With the new helper running the takeover is over: the count is gone, the repair stays counted.
	state := string(adapterTestSession(t, bed.store, bed.chat).AdapterState)
	if strings.Contains(state, "takeovers") || !strings.Contains(state, `"reissued":1`) {
		t.Fatalf("the takeover note stays after the new helper runs: %s", state)
	}
}
