package adapters_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/mcpserver"
	"github.com/zalkilabs/zalki/internal/model"
)

func requireHeldGrokSendWithoutWrites(t *testing.T, b *wakeBed) {
	t.Helper()
	before := grokReservationBytes(t, b)
	message, err := b.service.Send(t.Context(), bus.SendRequest{Actor: b.peerID, Capability: b.peerKey, To: b.chat, MessageID: model.NewUUID(), Body: "public setup cannot release a hold"})
	if err == nil || err.Error() != "The chat is not available now. Try again after it is used." || message.ID != "" {
		t.Fatal("public setup released the held chat", err)
	}
	if !reflect.DeepEqual(before, grokReservationBytes(t, b)) {
		t.Fatal("held send changed reservation, quota or admission files")
	}
}
func grokReservationBytes(t *testing.T, b *wakeBed) map[string][]byte {
	t.Helper()
	result := map[string][]byte{}
	for _, name := range []string{"messages", "flood", "open-messages", "transactions", "admission", "commits", "events"} {
		dir := filepath.Join(b.store.Dir(), name)
		err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) && path == dir {
				return nil
			}
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			result[path] = raw
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}

// A real authenticated tool acts for this exact chat. Public hooks, repair and
// listener setup above deliberately do not call this helper or release its hold.
func useGrokChatThroughMCP(t *testing.T, b *wakeBed, key string) {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", strings.TrimPrefix(b.chat, "grok:"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- mcpserver.RunFor(ctx, b.service, "grok", nil, serverIn, serverOut) }()
	defer func() {
		cancel()
		_ = serverIn.Close()
		_ = serverOut.Close()
		_ = clientIn.Close()
		_ = clientOut.Close()
		<-done
	}()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "grok-use-fixture", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"actor": b.chat, "capability": key}})
	if err != nil || result.IsError {
		t.Fatal("exact authenticated Grok tool failed", err)
	}
}
