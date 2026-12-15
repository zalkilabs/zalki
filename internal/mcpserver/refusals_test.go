package mcpserver

import (
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

type observed struct {
	name, actor, id string
	code            model.ErrorCode
	text            string
}

type observingBus struct {
	Bus
	mu    sync.Mutex
	calls []observed
}

func (b *observingBus) ObserveTool(name, actor, id string, _ time.Duration, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := observed{name: name, actor: actor, id: id, code: model.ErrorCodeOf(err)}
	if err != nil {
		call.text = err.Error()
	}
	b.calls = append(b.calls, call)
}

func (b *observingBus) take() []observed {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = nil
	return calls
}

// Every refusal before the tool leaves one line with the tool and the code, and
// nothing that the caller sent.
func TestARefusedCallIsLoggedOnceWithoutWhatTheCallerSent(t *testing.T) {
	service := &observingBus{Bus: newTestService(t)}
	client := connectRefusalClient(t, service)

	const secret = "caller-text-9f2c"
	proof := map[string]any{"actor": "claude:" + secret, "capability": secret}
	with := func(key string, value any) map[string]any {
		args := maps.Clone(proof)
		args[key] = value
		return args
	}
	for _, test := range []struct {
		name, tool, logged string
		args               map[string]any
		code               model.ErrorCode
	}{
		{"unknown field", "send_message", "send_message", with(secret, secret), model.CodeInvalidInput},
		{"missing credentials", "send_message", "send_message", map[string]any{"to": secret, "body": secret}, model.CodeInvalidInput},
		{"wrong type", "send_message", "send_message", with("to", 7), model.CodeInvalidInput},
		{"a proof as capability", "send_message", "send_message", map[string]any{"actor": secret, "capability": bus.CallProofPrefix + secret, "to": secret, "body": secret}, model.CodeInvalidInput},
		{"unknown tool", secret, "unknown", proof, model.CodeInvalidInput},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkOneRefusalLine(t, service, client, &mcp.CallToolParams{Name: test.tool, Arguments: test.args}, test.logged, test.code, secret)
		})
	}

	// A call that reaches its tool is logged by the tool alone, also when it fails.
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_agents", Arguments: proof})
	if err != nil || !result.IsError {
		t.Fatalf("expected the tool to refuse: %v %+v", err, result)
	}
	if calls := service.take(); len(calls) != 1 || calls[0].name != "list_agents" || calls[0].actor == "" {
		t.Fatalf("logged %+v, want only the tool's own line", calls)
	}
}

type identifyingBus struct {
	*observingBus
	grant bus.CallGrant
	err   error
}

func (b identifyingBus) AttestCall(map[string]any) (bus.CallGrant, bool, error) {
	return b.grant, true, b.err
}

// A client that identifies the chat has its own two refusals.
func TestARefusalOfAnIdentifiedCallIsLogged(t *testing.T) {
	const secret = "caller-text-5b1a"
	for _, test := range []struct {
		name string
		err  error
		code model.ErrorCode
	}{
		{"the chat is not identified", model.NewError(model.CodeUnauthorized, "no record for %s", secret), model.CodeUnauthorized},
		{"the caller names an actor", nil, model.CodeInvalidInput},
	} {
		t.Run(test.name, func(t *testing.T) {
			observer := &observingBus{Bus: newTestService(t)}
			client := connectRefusalClient(t, identifyingBus{observingBus: observer, grant: bus.CallGrant{Actor: "claude:x", Release: func() {}}, err: test.err})
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"actor": secret}})
			if err != nil || !result.IsError {
				t.Fatalf("expected a refusal: %v %+v", err, result)
			}
			calls := observer.take()
			if len(calls) != 1 || calls[0].name != "list_agents" || calls[0].code != test.code || calls[0].actor != "" || strings.Contains(calls[0].text, secret) {
				t.Fatalf("logged %+v, want one list_agents line with %s", calls, test.code)
			}
		})
	}
}

func connectRefusalClient(t *testing.T, service Bus) *mcp.ClientSession {
	t.Helper()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := newServer(service).Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func checkOneRefusalLine(t *testing.T, service *observingBus, client *mcp.ClientSession, call *mcp.CallToolParams, logged string, code model.ErrorCode, secret string) {
	t.Helper()
	result, err := client.CallTool(t.Context(), call)
	if err == nil && !result.IsError {
		t.Fatalf("the call was not refused: %+v", result)
	}
	calls := service.take()
	if len(calls) != 1 || calls[0].name != logged || calls[0].code != code {
		t.Fatalf("logged %+v, want one %s with %s", calls, logged, code)
	}
	if calls[0].actor != "" || calls[0].id != "" || strings.Contains(calls[0].text, secret) {
		t.Fatalf("the line carries what the caller sent: %+v", calls[0])
	}
}
