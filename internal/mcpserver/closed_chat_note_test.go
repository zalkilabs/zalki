package mcpserver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"

	"github.com/zalkilabs/zalki/internal/model"
)

// The closed-chat note requires evidence from the message's destination record.
func TestAQueuedMessageForAClosedChatSaysTheChatIsClosed(t *testing.T) {
	const sender, closed, open = "codex:11111111-1111-4111-8111-111111111111", "cursor:22222222-2222-4222-8222-222222222222", "cursor:33333333-3333-4333-8333-333333333333"
	names := map[string]string{open: ""}
	pending := func(to string, status model.DeliveryStatus) model.Message {
		return model.Message{From: sender, To: to, Status: status, RecipientClosed: to == closed && model.HookPendingStatus(status)}
	}
	for name, test := range map[string]struct {
		msg   model.Message
		names map[string]string
		want  string
	}{
		"closed chat":                        {pending(closed, model.StatusPendingActivity), names, model.ClosedChatNote},
		"closed chat, wake hint":             {pending(closed, model.StatusWakeWritten), names, model.ClosedChatNote},
		"listed chat":                        {pending(open, model.StatusPendingActivity), names, ""},
		"confirmed despite failed discovery": {pending(closed, model.StatusPendingActivity), nil, model.ClosedChatNote},
		"absent from partial discovery":      {pending(open, model.StatusPendingActivity), map[string]string{}, ""},
		"open despite failed discovery":      {pending(open, model.StatusPendingActivity), nil, ""},
		"delivered":                          {pending(closed, model.StatusContextEmitted), names, ""},
		"a native queue is queued":           {pending(closed, model.StatusAttempting), names, ""},
	} {
		view := deliveryView(MessageView{}, test.msg, sender, test.names)
		if view.Error != test.want {
			t.Fatalf("%s: error %q, want %q", name, view.Error, test.want)
		}
		if test.want != "" && view.State != stateQueued {
			t.Fatalf("%s: state %q, want queued", name, view.State)
		}
	}
}

// A message that was an attempt for good shows as unknown, with the public text, and it is not "failed".
func TestAnUnconfirmedAttemptShowsAsUnknownWithTheNote(t *testing.T) {
	const sender, gone = "codex:11111111-1111-4111-8111-111111111111", "claude:22222222-2222-4222-8222-222222222222"
	msg := model.Message{ID: model.NewUUID(), From: sender, To: gone, Status: model.StatusAttempting, CreatedAt: "2026-12-09T08:00:00Z", History: model.OpenHistory("2026-12-09T08:00:00Z")}
	if deliveryState(msg) != stateQueued {
		t.Fatal("an open attempt reads as queued")
	}
	if err := msg.SettleUnconfirmed(); err != nil {
		t.Fatal(err)
	}
	msg.To = "codex:22222222-2222-4222-8222-222222222222"
	view := messageViews([]model.Message{msg}, sender, nil, codexNotes)[0]
	if view.State != stateUnknown || view.Error != model.UnconfirmedNote {
		t.Fatalf("an unconfirmed attempt must be unknown with the public text: %+v", view)
	}
	msg.AcknowledgedAt = "2026-12-09T10:00:00Z"
	if deliveryState(msg) != stateRead {
		t.Fatal("a late acknowledgement must show as read")
	}
}

type historyDiscoveryFixture struct {
	*bus.Service
	discoveryFails bool
}

func (s historyDiscoveryFixture) DiscoverWithWarnings(string, string) ([]bus.AgentInfo, int, error) {
	if s.discoveryFails {
		return nil, 0, errors.New("discovery unavailable")
	}
	return []bus.AgentInfo{}, 1, nil
}

func TestSentPageRequiresRetiredDestinationEvenWithIncompleteDiscovery(t *testing.T) {
	service := newTestService(t)
	from, key, to, _ := registerPair(t, service.Store, "codex", model.NewUUID(), "cursor", model.NewUUID())
	id := model.NewUUID()
	reservePendingBody(t, service.Store, from.ID, key, to.ID, id, "body")
	args := toolArgs{Actor: from.ID, Capability: key, Sent: true}
	for _, fail := range []bool{true, false} {
		assertQueuedNote(t, historyDiscoveryFixture{service, fail}, args, "")
	}
	if err := service.Store.Update(to.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	assertQueuedNote(t, historyDiscoveryFixture{service, true}, args, model.ClosedChatNote)
	file := filepath.Join(service.Store.Dir(), "sessions", strings.ReplaceAll(to.ID, ":", "_")+".json")
	if err := os.WriteFile(file, []byte("unreadable session"), 0600); err != nil {
		t.Fatal(err)
	}
	assertQueuedNote(t, historyDiscoveryFixture{service, false}, args, "")
}

func assertQueuedNote(t *testing.T, reader Bus, args toolArgs, want string) {
	t.Helper()
	page := readFixtureMessages(t, reader, args)
	if len(page.Messages) != 1 || page.Messages[0].State != stateQueued || page.Messages[0].Error != want {
		t.Fatalf("sent page: %+v, want note %q", page, want)
	}
}

func reservePendingBody(t *testing.T, store bus.Store, from, key, to, id, body string) {
	t.Helper()
	request := bus.SendRequest{Actor: from, Capability: key, To: to, MessageID: id, Body: body}
	if _, _, _, err := store.ReserveMessage(request); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Finish(id, model.Receipt{Status: model.StatusPendingActivity}); err != nil {
		t.Fatal(err)
	}
}

func TestInboxPageAndExactReadLeavePendingDeliveryAlone(t *testing.T) {
	service := newTestService(t)
	from, key, to, toKey := registerPair(t, service.Store, "codex", model.NewUUID(), "cursor", model.NewUUID())
	id := model.NewUUID()
	body := strings.Repeat("<", 8*1024)
	reservePendingBody(t, service.Store, from.ID, key, to.ID, id, body)
	args := toolArgs{Actor: to.ID, Capability: toKey}
	page := readFixtureMessages(t, service, args)
	if len(page.Messages) != 1 || !page.Messages[0].BodyOmitted || page.Messages[0].Body != "" {
		t.Fatal("journal page should omit the oversized body")
	}
	assertMessageState(t, service, from.ID, key, id, stateQueued)
	args.MessageID = id
	page = readFixtureMessages(t, service, args)
	if len(page.Messages) != 1 || page.Messages[0].Body != body {
		t.Fatal("exact read should return the original body")
	}
	assertMessageState(t, service, from.ID, key, id, stateQueued)
}

func assertMessageState(t *testing.T, service Bus, actor, key, id string, want DeliveryState) {
	t.Helper()
	page := readFixtureMessages(t, service, toolArgs{Actor: actor, Capability: key, MessageID: id, Sent: true})
	if len(page.Messages) != 1 || page.Messages[0].State != want {
		t.Fatalf("sent message: %v, want %q", page.Messages, want)
	}
}

func readFixtureMessages(t *testing.T, service Bus, args toolArgs) MessagePage {
	t.Helper()
	client, ctx := testClient(t, service)
	return callDeliveryFixtureTool(t, ctx, client, "list_messages", map[string]any{
		"actor": args.Actor, "capability": args.Capability, "sent": args.Sent, "message_id": args.MessageID,
	}).Data
}
