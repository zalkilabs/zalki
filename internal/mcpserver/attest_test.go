package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/adapters/codex"
	"github.com/zalkilabs/zalki/internal/adapters/cursor"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// callCodex is the Codex adapter with a declared call id.
type callCodex struct{ codex.Adapter }

func (*callCodex) CallSource() agent.CallSource {
	return agent.CallSource{CallKey: "callId", SessionKey: "threadId"}
}

type attestedFixture struct {
	service           *bus.Service
	sender, target    model.Session
	senderKey, tgtKey string
}

func newAttestedFixture(t *testing.T) attestedFixture {
	t.Helper()
	t.Setenv("CODEX_HOME", t.TempDir())
	registry, err := agent.NewRegistry(&callCodex{codex.New(true, "")}, cursor.New())
	if err != nil {
		t.Fatal(err)
	}
	service := &bus.Service{Store: bus.StoreAt(filepath.Join(t.TempDir(), "state"), bus.WithRegistry(registry))}
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}
	sender, senderKey, target, targetKey := registerPair(t, service.Store, "codex", "60000000-0000-4000-8000-000000000001", "cursor", "60000000-0000-4000-8000-000000000002")
	return attestedFixture{service, sender, target, senderKey, targetKey}
}

func (f attestedFixture) meta(callID string) mcp.Meta {
	return mcp.Meta{"callId": callID, "threadId": strings.TrimPrefix(f.sender.ID, "codex:")}
}

// proofShape is the text of a call proof: it must never reach a result.
var proofShape = regexp.MustCompile(`call-[0-9a-f]{8}-[0-9a-f]{4}`)

func call(t *testing.T, client *mcp.ClientSession, ctx context.Context, name string, meta mcp.Meta, arguments any) string {
	t.Helper()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Meta: meta, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if proofShape.Match(raw) {
		t.Fatalf("%s: the result shows a call proof: %s", name, raw)
	}
	if result.IsError {
		return "ERROR " + string(raw)
	}
	return string(raw)
}

func TestAHostIdentifiedCallNeedsNoCredentials(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-send"); err != nil {
		t.Fatal(err)
	}
	got := call(t, client, ctx, "send_message", f.meta("call-send"), map[string]any{"to": f.target.ID, "body": "hello"})
	if strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	messages, err := f.service.Store.Messages(f.target.ID, f.tgtKey)
	if err != nil || len(messages) != 1 || messages[0].From != f.sender.ID || messages[0].Body != "hello" {
		t.Fatalf("stored messages %+v err %v", messages, err)
	}
	if strings.Contains(got, "call-send") {
		t.Fatalf("the result shows the call id: %s", got)
	}
}

func TestAHostIdentifiedListMarksTheCaller(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-list"); err != nil {
		t.Fatal(err)
	}
	got := call(t, client, ctx, "list_agents", f.meta("call-list"), nil)
	var out struct {
		Data []struct {
			ID   string `json:"id"`
			Self bool   `json:"self"`
		} `json:"data"`
	}
	var result mcp.CallToolResult
	if err := json.Unmarshal([]byte(got), &result); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	selves := 0
	for _, row := range out.Data {
		if row.Self {
			selves++
			if row.ID != f.sender.ID {
				t.Fatalf("self is %s", row.ID)
			}
		}
	}
	if selves != 1 {
		t.Fatalf("%d rows marked self in %s", selves, got)
	}
}

func TestAHostIdentifiedCallThatSendsCredentialsIsRefused(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	for _, extra := range []map[string]any{
		{"actor": f.sender.ID},
		{"capability": f.senderKey},
		{"actor": f.sender.ID, "capability": f.senderKey},
	} {
		if err := f.service.Store.RecordCall(f.sender.ID, "call-cred"); err != nil {
			t.Fatal(err)
		}
		arguments := map[string]any{"to": f.target.ID, "body": "hello"}
		for key, value := range extra {
			arguments[key] = value
		}
		got := call(t, client, ctx, "send_message", f.meta("call-cred"), arguments)
		if !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "without actor and capability") || strings.Contains(got, f.senderKey) {
			t.Fatalf("extra %v: %s", extra, got)
		}
	}
	if messages, _ := f.service.Store.Messages(f.target.ID, f.tgtKey); len(messages) != 0 {
		t.Fatalf("a refused call sent %d messages", len(messages))
	}
}

func TestAHostIdentifiedCallWithoutARecordIsRefusedEvenWithTheCapability(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	got := call(t, client, ctx, "send_message", f.meta("call-none"), map[string]any{"to": f.target.ID, "body": "hello"})
	if !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "cannot tell which chat") || strings.Contains(got, "call-none") {
		t.Fatal(got)
	}
	got = call(t, client, ctx, "send_message", f.meta("call-none"), map[string]any{"actor": f.sender.ID, "capability": f.senderKey, "to": f.target.ID, "body": "hello"})
	if !strings.HasPrefix(got, "ERROR") {
		t.Fatalf("a call that names the host id fell back to the capability: %s", got)
	}
}

func TestAHostRecordWorksOnceInTheServer(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-once"); err != nil {
		t.Fatal(err)
	}
	arguments := map[string]any{"to": f.target.ID, "body": "hello"}
	if got := call(t, client, ctx, "send_message", f.meta("call-once"), arguments); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	if got := call(t, client, ctx, "send_message", f.meta("call-once"), arguments); !strings.HasPrefix(got, "ERROR") {
		t.Fatalf("a replay of the same call id worked: %s", got)
	}
}

func TestACallWithNullArgumentsIsStillIdentified(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-null"); err != nil {
		t.Fatal(err)
	}
	if got := call(t, client, ctx, "list_messages", f.meta("call-null"), nil); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
}

func TestACallWithoutAHostIdKeepsTheCapabilityRules(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	got := call(t, client, ctx, "send_message", nil, map[string]any{"actor": f.target.ID, "capability": f.tgtKey, "to": f.sender.ID, "body": "hello"})
	if strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	got = call(t, client, ctx, "send_message", mcp.Meta{"progressToken": 3}, map[string]any{"to": f.sender.ID, "body": "hello"})
	if !strings.HasPrefix(got, "ERROR") || !strings.Contains(got, "actor and capability is required") {
		t.Fatalf("a call with no identity at all: %s", got)
	}
}

func TestNoToolResultShowsAProof(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	for _, name := range []string{"list_agents", "list_messages", "set_task"} {
		callID := "call-shape-" + name
		if err := f.service.Store.RecordCall(f.sender.ID, callID); err != nil {
			t.Fatal(err)
		}
		arguments := map[string]any(nil)
		if name == "set_task" {
			arguments = map[string]any{"task": "x"}
		}
		got := call(t, client, ctx, name, f.meta(callID), arguments)
		if strings.Contains(got, "call-"+"shape") {
			t.Fatalf("%s result shows an id: %s", name, got)
		}
		if strings.HasPrefix(got, "ERROR") {
			t.Fatalf("%s: %s", name, got)
		}
	}
}

// holdingBus keeps the grants alive, as if the attested calls were still running.
type holdingBus struct {
	*bus.Service
	last    bus.CallGrant
	release []func()
}

func (h *holdingBus) AttestCall(meta map[string]any) (bus.CallGrant, bool, error) {
	grant, attested, err := h.Service.AttestCall(meta)
	if err == nil && attested {
		h.last = grant
		h.release = append(h.release, grant.Release)
		grant.Release = func() {}
	}
	return grant, attested, err
}

func TestAProofIsRefusedAsAnArgumentOfACallTheClientDidNotIdentify(t *testing.T) {
	f := newAttestedFixture(t)
	held := &holdingBus{Service: f.service}
	client, ctx := testClient(t, held)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-held"); err != nil {
		t.Fatal(err)
	}
	if got := call(t, client, ctx, "list_messages", f.meta("call-held"), nil); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	proof := held.last.Proof
	if !strings.HasPrefix(proof, bus.CallProofPrefix) {
		t.Fatal("a proof must start with the prefix")
	}
	for _, meta := range []mcp.Meta{nil, {"progressToken": 1}} {
		got := call(t, client, ctx, "send_message", meta, map[string]any{"actor": f.sender.ID, "capability": proof, "to": f.target.ID, "body": "as the chat"})
		if !strings.HasPrefix(got, "ERROR") || strings.Contains(got, proof) {
			t.Fatalf("a live proof worked as an argument: %s", got)
		}
	}
	if messages, _ := f.service.Store.Messages(f.target.ID, f.tgtKey); len(messages) != 0 {
		t.Fatalf("%d messages were sent with a proof as an argument", len(messages))
	}
}

func TestNoErrorOfAnAttestedCallShowsAProof(t *testing.T) {
	f := newAttestedFixture(t)
	client, ctx := testClient(t, f.service)
	cases := []struct {
		name      string
		arguments any
	}{
		{"send_message", map[string]any{"to": 5, "body": "x"}},
		{"send_message", map[string]any{"to": f.target.ID}},
		{"send_message", map[string]any{"to": f.target.ID, "body": strings.Repeat("x", 20000)}},
		{"send_message", map[string]any{"to": "nobody-here", "body": "x"}},
		{"send_message", map[string]any{"to": f.target.ID, "body": "x", "Capability": "zz"}},
		{"send_message", map[string]any{"to": f.target.ID, "body": "x", "unknown": 1}},
		{"send_message", []any{1, 2}},
		{"send_message", "text"},
		{"ack_message", map[string]any{"message_id": "not-a-uuid"}},
		{"ack_message", map[string]any{"message_id": "60000000-0000-4000-8000-0000000000ff"}},
		{"watch_agent", map[string]any{"to": f.sender.ID}},
		{"set_task", map[string]any{"task": 7}},
	}
	for index, test := range cases {
		callID := "call-error-" + string(rune('a'+index))
		if err := f.service.Store.RecordCall(f.sender.ID, callID); err != nil {
			t.Fatal(err)
		}
		// call() fails the test when the result has the shape of a proof.
		_ = call(t, client, ctx, test.name, f.meta(callID), test.arguments)
	}
	if err := f.service.Store.RecordCall(f.sender.ID, "call-error-tool"); err != nil {
		t.Fatal(err)
	}
	_, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "no_such_tool", Meta: f.meta("call-error-tool"), Arguments: map[string]any{}})
	if err == nil || proofShape.MatchString(err.Error()) {
		t.Fatalf("an unknown tool: %v", err)
	}
}

// capturingBus remembers the proof of the last attested call and leaves its Release alone.
type capturingBus struct {
	*bus.Service
	proof string
}

func (c *capturingBus) AttestCall(meta map[string]any) (bus.CallGrant, bool, error) {
	grant, attested, err := c.Service.AttestCall(meta)
	if err == nil && attested {
		c.proof = grant.Proof
	}
	return grant, attested, err
}

func TestAProofEndsWhenItsCallReturns(t *testing.T) {
	f := newAttestedFixture(t)
	captured := &capturingBus{Service: f.service}
	client, ctx := testClient(t, captured)
	if err := f.service.Store.RecordCall(f.sender.ID, "call-ends"); err != nil {
		t.Fatal(err)
	}
	if got := call(t, client, ctx, "list_messages", f.meta("call-ends"), nil); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	if captured.proof == "" {
		t.Fatal("no proof was made")
	}
	_, err := f.service.Send(ctx, bus.SendRequest{Actor: f.sender.ID, Capability: captured.proof, To: f.target.ID, Body: "after the call"})
	if model.ErrorCodeOf(err) != model.CodeUnauthorized {
		t.Fatalf("a proof still worked after its call returned: %v", err)
	}
}

func TestTheArgumentsOfAnAttestedCallNeverCarryTheProof(t *testing.T) {
	f := newAttestedFixture(t)
	captured := &capturingBus{Service: f.service}
	var seen []byte
	server := newServer(captured)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if params, ok := request.GetParams().(*mcp.CallToolParamsRaw); ok && method == "tools/call" {
				seen = append([]byte(nil), params.Arguments...)
			}
			return next(ctx, method, request)
		}
	})
	ct, st := mcp.NewInMemoryTransports()
	ctx := t.Context()
	serverSession, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := f.service.Store.RecordCall(f.sender.ID, "call-args"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "list_messages", Meta: f.meta("call-args")}); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 || captured.proof == "" || strings.Contains(string(seen), captured.proof) || proofShape.Match(seen) {
		t.Fatalf("arguments seen by the tool checks: %s", seen)
	}
}
