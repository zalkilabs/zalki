package mcpserver

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/bus"
)

// toolListBytes is the size of the tools/list result of a server started for the client, measured the way the
// default budget test above measures it.
func toolListBytes(t *testing.T, client string) int {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server, err := newServerFor(&bus.Service{Store: newTestStore(t)}, client, grok.StartInstruction).Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "cost-fixture", Version: "0"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(tools)
	return len(encoded)
}

// The tool list of the Grok Build server is the common list plus connect and listen. Its budget is the
// size including the approved optional unavailable flag and last_turn value in list_agents rows.
func TestTheGrokToolListStaysInItsBudget(t *testing.T) {
	common, grokBytes := toolListBytes(t, ""), toolListBytes(t, "grok")
	t.Logf("common %d bytes, grok %d bytes", common, grokBytes)
	if grokBytes > 14166 {
		t.Fatalf("the tool list for Grok Build exceeded its budget: %d bytes", grokBytes)
	}
}
