package adapters_test

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// Each hook uses the fixture registry and session of the named chat.
func (b *wakeBed) tool(chat, event, name string) string {
	b.t.Helper()
	return grokEvent(b.t, b.store, chat, event, map[string]any{"tool_name": name})
}

func (b *wakeBed) firstKey() string {
	b.t.Helper()
	answer := b.tool(grokChat, "PostToolUse", "zalki__list_agents")
	key := keyInText.FindStringSubmatch(answer)
	if key == nil || startCodeInText.MatchString(answer) {
		b.t.Fatal("the first lookup must supply only the chat's credentials")
	}
	return key[1]
}

func (b *wakeBed) code(key string) string {
	b.t.Helper()
	code, err := b.service.IssueListenNonce(b.chat, key)
	if err != nil || code == "" {
		b.t.Fatal("listen did not issue a code", err)
	}
	return code
}

func requireWakeOffer(t *testing.T, text string, firstLookup bool) {
	t.Helper()
	if !strings.Contains(text, "`listen`") || strings.Contains(text, "`list_agents`") != firstLookup ||
		keyInText.MatchString(text) || startCodeInText.MatchString(text) || strings.Contains(text, "[zalki message ") {
		t.Fatal("the offer had the wrong bootstrap instructions or carried a key, command or message")
	}
}

func TestAutomaticFirstUseStaysInItsChatAndIssuesOneCode(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	bed := newWakeBed(t, grokChat, other)
	for _, id := range []string{grokChat, other} {
		grokEvent(t, bed.store, id, "SessionStart", nil)
	}
	before := adapterTestSession(t, bed.store, "grok:"+other)
	first := adapterTestSession(t, bed.store, bed.chat)
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), true)
	now := adapterTestSession(t, bed.store, bed.chat)
	if first.KeyHash != now.KeyHash || now.Listener != nil {
		t.Fatal("the first offer changed the key or installed a lease")
	}
	if again := bed.tool(grokChat, "PostToolUse", "read_file"); again != "" {
		t.Fatal("a second ordinary tool repeated the first offer")
	}
	key := bed.firstKey()
	claimed := adapterTestSession(t, bed.store, bed.chat)
	code := bed.code(key)
	if code == "" || claimed.Listener != nil {
		t.Fatal("getting the chat key installed a lease")
	}
	if repeated := bed.tool(grokChat, "PostToolUse", "zalki__list_agents"); repeated != "" {
		t.Fatal("a repeated lookup returned credentials or another offer")
	}
	if _, err := bed.service.IssueListenNonce(bed.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatal("a repeated listen did not preserve the issued code")
	}
	if after := adapterTestSession(t, bed.store, bed.chat); after.KeyHash != claimed.KeyHash || after.Listener != nil {
		t.Fatal("a repeat changed the chat's key or listener")
	}
	after := adapterTestSession(t, bed.store, "grok:"+other)
	if after.KeyHash != before.KeyHash || !reflect.DeepEqual(after.Listener, before.Listener) || !bytes.Equal(before.AdapterState, after.AdapterState) {
		t.Fatal("setup in the first chat changed the other chat")
	}
}

func TestAnOfferLeavesAnotherChatsActiveListenerAlone(t *testing.T) {
	const other = "11111111-2222-4333-8444-555555555555"
	bed := newWakeBed(t, grokChat, other)
	for _, id := range []string{grokChat, other} {
		grokEvent(t, bed.store, id, "SessionStart", nil)
	}
	otherBed := *bed
	otherBed.chat = "grok:" + other
	key := keyInText.FindStringSubmatch(bed.tool(other, "PostToolUse", "zalki__list_agents"))
	if key == nil {
		t.Fatal("the other chat did not receive its own first key")
	}
	h := otherBed.start(otherBed.code(key[1]))
	otherBed.waitRunning(h)
	before := adapterTestSession(t, bed.store, otherBed.chat)
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), true)
	bed.code(bed.firstKey())
	after := adapterTestSession(t, bed.store, otherBed.chat)
	if before.KeyHash != after.KeyHash || !reflect.DeepEqual(before.Listener, after.Listener) || !bytes.Equal(before.AdapterState, after.AdapterState) {
		t.Fatal("the other chat's active registration changed")
	}
	grokEvent(t, bed.store, other, "Stop", nil)
	if msg := otherBed.send("still here"); msg.Status != model.StatusWakeWritten {
		t.Fatal("the other chat lost its active listener")
	}
	otherBed.end(h, "other chat helper")
}

func TestFailedAutomaticSetupLeavesNextToolDelivery(t *testing.T) {
	for _, tool := range []string{"zalki__list_agents", "zalki__listen"} {
		t.Run(tool, func(t *testing.T) { checkFailedSetup(t, tool) })
	}
}

func checkFailedSetup(t *testing.T, tool string) {
	t.Helper()
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", nil)
	key := ""
	if tool == "zalki__listen" {
		key = bed.firstKey()
	}
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), key == "")
	id := bed.send("ordinary delivery after failed setup").ID
	if got := bed.tool(grokChat, "PostToolUseFailure", tool); got != "" {
		t.Fatal("the failed setup produced more instructions or took the waiting message")
	}
	if health := listenerHealth(t, bed.store, bed.chat); health != "not_armed" {
		t.Fatal("doctor did not report the absent helper")
	}
	if after := adapterTestSession(t, bed.store, bed.chat); after.Receive.IdleWake || after.Receive.Delivery != "next_hook" {
		t.Fatal("the unissued setup offer advertised idle wake instead of next-tool delivery")
	}
	text := bed.tool(grokChat, "PostToolUse", "read_file")
	if strings.Count(text, "[zalki message "+id+"]") != 1 || strings.Contains(text, "`listen`") {
		t.Fatal("the first normal tool did not deliver just the queued message and any first key")
	}
	if again := bed.tool(grokChat, "PostToolUse", "read_file"); again != "" {
		t.Fatal("the following hook repeated the message or the offer")
	}
}

// The helper runs in the test process. Message bodies, reply IDs and receipts go through the real store.
func TestTwoIdleMessagesGetOneLinkedReplyEachBeforeRearm(t *testing.T) {
	bed := newWakeBed(t, grokChat)
	grokEvent(t, bed.store, grokChat, "SessionStart", nil)
	requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "read_file"), true)
	key := bed.firstKey()
	code := bed.code(key)
	parents := make(map[string]int)
	for round := 0; round < 2; round++ {
		h := bed.start(code)
		bed.waitRunning(h)
		if _, err := bed.service.IssueListenNonce(bed.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
			t.Fatal("an active listener could be replaced by automatic listen")
		}
		grokEvent(t, bed.store, grokChat, "Stop", nil)
		msg := bed.send("idle request")
		if msg.Status != model.StatusWakeWritten || !strings.HasPrefix(bed.end(h, "idle helper"), "A Zalki message is waiting.") {
			t.Fatal("the independent idle request did not wake the helper")
		}
		parents[msg.ID] = 0
		out := bed.tool(grokChat, "PostToolUse", "zalki__list_messages")
		if strings.Count(out, "[zalki message "+msg.ID+"]") != 1 || strings.Contains(out, "`listen`") {
			t.Fatal("inbox delivery did not preserve the exact ID in a separate exchange")
		}
		if _, err := bed.service.IssueListenNonce(bed.chat, key); model.ErrorCodeOf(err) != model.CodeConflict {
			t.Fatal("re-arm was available before the reply")
		}
		reply, err := bed.service.Reply(t.Context(), bus.ReplyRequest{Actor: bed.chat, Capability: key, MessageID: msg.ID, Body: "received"})
		if err != nil || reply.ReplyTo != msg.ID {
			t.Fatal("the reply was not committed against its parent", err)
		}
		requireWakeOffer(t, bed.tool(grokChat, "PostToolUse", "zalki__reply_message"), false)
		if again := bed.tool(grokChat, "PostToolUse", "read_file"); again != "" {
			t.Fatal("a completed wake produced two offers")
		}
		next := bed.code(key)
		if code == next {
			t.Fatal("re-arm reused a spent code")
		}
		code = next
	}
	checkLinkedReplies(t, bed, key, parents)
}

func checkLinkedReplies(t *testing.T, bed *wakeBed, key string, parents map[string]int) {
	t.Helper()
	batch, err := (&bus.Service{Store: bed.store}).ReadMessages(bus.MessageQuery{Actor: bed.chat, Capability: key, Sent: true, To: bed.peerID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range batch.Messages {
		parents[reply.ReplyTo]++
	}
	if len(parents) != 2 {
		t.Fatal("unexpected reply parent")
	}
	for _, count := range parents {
		if count != 1 {
			t.Fatal("an original ID did not get exactly one reply")
		}
	}
}
