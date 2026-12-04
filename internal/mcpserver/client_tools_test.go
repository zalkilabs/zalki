package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/bus"
)

func listedTools(t *testing.T, client string) []*mcp.Tool {
	t.Helper()
	ctx, cancel := t.Context(), func() {}
	defer cancel()
	service := newTestService(t)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server, err := newServerFor(service, client, grok.StartInstruction).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client-tools", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Tools
}

// A server that is not started for a client lists exactly the common tools, byte for byte, whatever
// the name of an unknown client is.
func TestTheToolListOfEveryOtherServerIsUnchanged(t *testing.T) {
	common, _ := json.Marshal(listedTools(t, ""))
	for _, client := range []string{"claude", "codex", "cursor", "antigravity", "other"} {
		if got, _ := json.Marshal(listedTools(t, client)); string(got) != string(common) {
			t.Fatalf("the tool list for %q changed:\n%s\n%s", client, got, common)
		}
	}
	for _, tool := range listedTools(t, "") {
		if tool.Name == "connect" || tool.Name == "listen" {
			t.Fatalf("the %s tool is in the common list", tool.Name)
		}
	}
}

func TestTheGrokServerListsTheCommonToolsAndConnect(t *testing.T) {
	common, grok := listedTools(t, ""), listedTools(t, "grok")
	if len(grok) != len(common)+2 {
		t.Fatalf("%d tools for grok, %d common", len(grok), len(common))
	}
	var connectSchema []byte
	found := false
	var rest []*mcp.Tool
	listens := 0
	for _, tool := range grok {
		if tool.Name == "listen" {
			listens++
			continue
		}
		if tool.Name == "connect" {
			connectSchema, found = marshalled(tool.InputSchema), true
			continue
		}
		rest = append(rest, tool)
	}
	// The server lists tools by name, so connect has its place in that order; the others are the common
	// ones, unchanged.
	a, _ := json.Marshal(common)
	b, _ := json.Marshal(rest)
	if !found || listens != 1 {
		t.Fatalf("the grok tools: connect listed %v, listen listed %d times", found, listens)
	}
	if string(a) != string(b) {
		t.Fatalf("the common tools changed for grok:\n%s\n%s", a, b)
	}
	if string(connectSchema) != `{"additionalProperties":false,"properties":{},"type":"object"}` {
		t.Fatalf("connect schema: %s", connectSchema)
	}
}

func marshalled(value any) []byte {
	raw, _ := json.Marshal(value)
	return raw
}

func TestTheConnectToolTakesNoArgumentsAndAnswersWithAFixedSentence(t *testing.T) {
	ctx := t.Context()
	service := newTestService(t)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server, err := newServerFor(service, "grok", grok.StartInstruction).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "connect", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "connect", Arguments: map[string]any{}})
	if err != nil || result.IsError {
		t.Fatalf("connect: %v %+v", err, result)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if string(raw) != `{"data":"`+connectAnswer+`"}` {
		t.Fatalf("answer: %s", raw)
	}
	// Anything it is given is refused: no actor, no key.
	if withKey, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "connect", Arguments: map[string]any{"actor": "grok:x", "capability": "k"}}); err == nil && !withKey.IsError {
		t.Fatal("connect accepted arguments")
	}
}

func TestOnlyKnownClientsHaveTools(t *testing.T) {
	for client, want := range map[string]bool{"": true, "grok": true, "Grok": false, "claude": false, "grok2": false} {
		if got := ValidClient(client); got != want {
			t.Errorf("%q: %v, want %v", client, got, want)
		}
	}
}

// The listen tool is for a chat that shows its key: it asks the bus for a start code with that key and
// answers with the one command. A refusal answers with the error and no command.
func TestTheListenToolAnswersWithTheStartCommandForTheChatsOwnKey(t *testing.T) {
	ctx := t.Context()
	run := func(fake *fakeBus, arguments map[string]any) *mcp.CallToolResult {
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		server, err := newServerFor(fake, "grok", grok.StartInstruction).Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		session, err := mcp.NewClient(&mcp.Implementation{Name: "listen", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "listen", Arguments: arguments})
		if err != nil {
			return &mcp.CallToolResult{IsError: true}
		}
		return result
	}
	fake := &fakeBus{}
	result := run(fake, map[string]any{"actor": "grok:x", "capability": "k"})
	raw, _ := json.Marshal(result.StructuredContent)
	if result.IsError || len(fake.calls) != 1 || fake.calls[0] != "IssueListenNonce:grok:x:k" || !strings.HasSuffix(string(raw), ` grok-listen nonce-x"}`) {
		t.Fatalf("listen: %s calls %v", raw, fake.calls)
	}
	refused := &fakeBus{err: errors.New("refused: grok:x")}
	if result := run(refused, map[string]any{"actor": "grok:x", "capability": "k"}); !result.IsError {
		t.Fatal("a refused listen was not an error")
	}
	if result := run(&fakeBus{}, map[string]any{"actor": "grok:x"}); !result.IsError {
		t.Fatal("listen without a key was accepted")
	}
}

// A refused key is answered in the words of the client for Grok Build only; every other refusal and every
// other client keeps the usual text.
func TestAWrongKeyIsAnsweredInTheWordsOfTheClientForGrokOnly(t *testing.T) {
	ctx := t.Context()
	store := newTestStore(t)
	chat, key, err := store.Register("cursor", "00000000-0000-4000-8000-0000000000aa", "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	service := &bus.Service{Store: store}
	text := func(client string, arguments map[string]any) string {
		clientTransport, serverTransport := mcp.NewInMemoryTransports()
		server, err := newServerFor(service, client, grok.StartInstruction).Connect(ctx, serverTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Close()
		session, err := mcp.NewClient(&mcp.Implementation{Name: "key", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result)
		return string(raw)
	}
	wrong := map[string]any{"actor": chat.ID, "capability": strings.Repeat("0", 72)}
	if got := text("grok", wrong); !isErrorResult(got) || !strings.Contains(got, keyNoLongerValid) {
		t.Fatalf("grok, wrong key: %s", got)
	}
	if got := text("", wrong); !isErrorResult(got) || strings.Contains(got, keyNoLongerValid) || !strings.Contains(got, "wrong session capability") {
		t.Fatalf("no client, wrong key: %s", got)
	}
	// A refusal that is not about the key keeps its words, for Grok Build too.
	if got := text("grok", map[string]any{"actor": "cursor:00000000-0000-4000-8000-0000000000bb", "capability": strings.Repeat("0", 72)}); !isErrorResult(got) || strings.Contains(got, keyNoLongerValid) {
		t.Fatalf("grok, unknown chat: %s", got)
	}
	if got := text("grok", map[string]any{"actor": chat.ID, "capability": key}); isErrorResult(got) {
		t.Fatalf("grok, right key was refused: %s", got)
	}
	if keyNoLongerValid != "This chat's Zalki key is no longer valid. Ask the user to type /zalki-connect in this chat." {
		t.Fatal("the words of the refusal changed")
	}
}

// isErrorResult says whether the tool result in raw is an error result.
func isErrorResult(raw string) bool {
	var parsed struct {
		IsError bool `json:"isError"`
	}
	_ = json.Unmarshal([]byte(raw), &parsed)
	return parsed.IsError
}
