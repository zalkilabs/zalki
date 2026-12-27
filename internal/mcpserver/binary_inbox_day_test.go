package mcpserver

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// A normal day through the real binary: send, read the inbox, acknowledge,
// read again, restart the MCP server, send and read again. Each inbox list
// shows exactly the messages that still wait, and it is the same list when
// the next read has to scan every message file.
func TestInboxOverANormalDayWithTheRealBinary(t *testing.T) {
	binary := os.Getenv("ZALKI_TEST_BINARY")
	if binary == "" {
		t.Skip("set ZALKI_TEST_BINARY to test the inbox with the real binary")
	}
	state := filepath.Join(t.TempDir(), "state")
	ctx, cancel := mcpStageContext(t, binary)
	defer cancel()
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	sender, senderKey, receiver, receiverKey := registerPair(t, store, "cursor", model.NewUUID(), "cursor", model.NewUUID())
	send := func(session *mcp.ClientSession) string {
		t.Helper()
		id := model.NewUUID()
		callDeliveryFixtureTool(t, ctx, session, "send_message", map[string]any{
			"actor": sender.ID, "capability": senderKey, "to": receiver.ID, "message_id": id, "body": "normal day",
		})
		return id
	}
	inbox := func(session *mcp.ClientSession, history bool) []string {
		t.Helper()
		page := callDeliveryFixtureTool(t, ctx, session, "list_messages", map[string]any{
			"actor": receiver.ID, "capability": receiverKey, "history": history,
		})
		ids := make([]string, 0, len(page.Data.Messages))
		for _, message := range page.Data.Messages {
			ids = append(ids, message.ID)
		}
		slices.Sort(ids)
		return ids
	}
	want := func(ids ...string) []string {
		slices.Sort(ids)
		return ids
	}

	morning := connectUpgradeMCP(t, ctx, binary, state)
	first, second, third := send(morning), send(morning), send(morning)
	if got := inbox(morning, false); !slices.Equal(got, want(first, second, third)) {
		t.Fatalf("first inbox = %v", got)
	}
	callDeliveryFixtureTool(t, ctx, morning, "ack_message", map[string]any{
		"actor": receiver.ID, "capability": receiverKey, "message_id": second,
	})
	if got := inbox(morning, false); !slices.Equal(got, want(first, third)) {
		t.Fatalf("inbox after the acknowledgement = %v", got)
	}
	if err := morning.Close(); err != nil {
		t.Fatal(err)
	}

	afternoon := connectUpgradeMCP(t, ctx, binary, state)
	fourth := send(afternoon)
	waiting := want(first, third, fourth)
	if got := inbox(afternoon, false); !slices.Equal(got, waiting) {
		t.Fatalf("inbox after the restart = %v, want %v", got, waiting)
	}
	if got := inbox(afternoon, true); !slices.Equal(got, want(first, second, third, fourth)) {
		t.Fatalf("history = %v", got)
	}
	if _, err := os.Stat(filepath.Join(state, "unread", "position.json")); err != nil {
		t.Fatalf("the inbox reads wrote no unread position: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(state, "unread")); err != nil {
		t.Fatal(err)
	}
	if got := inbox(afternoon, false); !slices.Equal(got, waiting) {
		t.Fatalf("inbox from a scan of every file = %v, want %v", got, waiting)
	}
}
