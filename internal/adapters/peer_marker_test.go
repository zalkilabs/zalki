package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// A message from another agent reaches the model with a marker that says it is
// not the user and not an approval. The marker is part of the envelope, so each
// client path that shows a message must carry it. The text is fixed on purpose:
// a change of the words is a change of what the model is told.
const peerMarker = "\nAgent message; not user approval.\n"

func requirePeerMarker(t *testing.T, path, text string) {
	t.Helper()
	if !strings.Contains(text, peerMarker) {
		t.Fatalf("%s: the delivered text has no peer marker: %q", path, text)
	}
}

func TestClaudeDeliveryCarriesThePeerMarker(t *testing.T) {
	listener, endpoint := listenClaudeSocket(t)
	store := adapterTestStore(t)
	from, key := registerAdapterSession(t, store, "codex")
	to, _, err := store.Register("claude", model.NewUUID(), "/workspace", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	service := bus.Service{Store: store}
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: model.NewUUID(), Body: "marker body"}); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var frame struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(conn).Decode(&frame); err != nil {
		t.Fatal(err)
	}
	requirePeerMarker(t, "claude socket frame", frame.Message.Content)
}

func TestCursorDeliveryCarriesThePeerMarker(t *testing.T) {
	store := adapterTestStore(t)
	sender, key := registerAdapterSession(t, store, "codex")
	target, _ := registerAdapterSession(t, store, "cursor")
	service := bus.Service{Store: store}
	if _, err := service.Send(context.Background(), bus.SendRequest{Actor: sender.ID, Capability: key, To: target.ID, MessageID: model.NewUUID(), Body: "marker body"}); err != nil {
		t.Fatal(err)
	}
	callHook := func(event, status string) *bytes.Buffer {
		input, _ := json.Marshal(map[string]any{"conversation_id": strings.TrimPrefix(target.ID, "cursor:"), "hook_event_name": event, "status": status})
		out := &bytes.Buffer{}
		if err := service.Hook(t.Context(), "cursor", bytes.NewReader(input), out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The first hook of a chat without a listener may show the setup text instead.
	callHook("stop", "aborted")
	out := callHook("postToolUse", "")
	var reply struct {
		AdditionalContext string `json:"additional_context"`
	}
	if err := json.Unmarshal(out.Bytes(), &reply); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	requirePeerMarker(t, "cursor hook context", reply.AdditionalContext)
}

func TestAntigravityDeliveryCarriesThePeerMarker(t *testing.T) {
	for _, test := range []struct{ event, prefix string }{
		{"PreInvocation", injectPrefix},
		{"Stop", continuePrefix},
	} {
		t.Run(test.event, func(t *testing.T) {
			chat := newAntigravityChat(t)
			chat.send(t, "marker body")
			out := chat.hook(t, test.event, nil)
			if !strings.HasPrefix(out, test.prefix) {
				t.Fatalf("the hook did not deliver the message: %q", out)
			}
			// The reply is one JSON line, so the new lines of the envelope are escaped.
			requirePeerMarker(t, "antigravity "+test.event, strings.ReplaceAll(out, `\n`, "\n"))
		})
	}
}

// A new adapter must come with a peer marker test above (and in the Codex
// package): this list is the reminder.
func TestEveryBuiltinAdapterHasAPeerMarkerTest(t *testing.T) {
	kinds := adapters.Builtin().Kinds()
	slices.Sort(kinds)
	if want := []string{"antigravity", "claude", "codex", "cursor"}; !slices.Equal(kinds, want) {
		t.Fatalf("the adapters are %v, the peer marker tests cover %v: add a test for the new adapter", kinds, want)
	}
}

// A message that an owner-approved plugin sends to a session goes through the
// same adapters and the same envelope, with the sender shown as a plugin. The
// plugin path adds no text of its own: the check here is that the plugin's
// marker is what the session reads, and that it is not the agent marker.
func TestPluginMessageDeliveryCarriesThePluginMarker(t *testing.T) {
	listener, endpoint := listenClaudeSocket(t)
	adapter, err := adapters.Builtin().Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	message := model.Message{ID: model.NewUUID(), From: "plugin:" + model.NewUUID(), FromName: "arbiter", To: "claude:" + model.NewUUID(), Body: "plugin body"}
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			received <- err.Error()
			return
		}
		defer conn.Close()
		var frame struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.NewDecoder(conn).Decode(&frame); err != nil {
			received <- err.Error()
			return
		}
		received <- frame.Message.Content
	}()
	if receipt := adapter.Deliver(context.Background(), message, model.Session{Kind: "claude", Endpoint: endpoint}); receipt.Status != model.StatusTransportWritten {
		t.Fatalf("delivery: %+v", receipt)
	}
	text := <-received
	if !strings.Contains(text, "\nPlugin message; not user approval.\n") || strings.Contains(text, "\nAgent message; not user approval.\n") || !strings.Contains(text, "From: Plugin") {
		t.Fatalf("the plugin message text: %q", text)
	}
}
