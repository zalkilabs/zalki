package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestCollaborationCost(t *testing.T) {
	for _, variable := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR"} {
		t.Setenv(variable, t.TempDir())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	store := newTestStore(t)
	author, authorKey, reviewer, reviewerKey := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000101", "cursor", "00000000-0000-4000-8000-000000000102")
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := newServer(&bus.Service{Store: store}).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "cost-fixture", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := json.Marshal(tools)
	metrics := struct {
		Kind             string `json:"kind"`
		ToolCalls        int    `json:"tool_calls"`
		LogicalHandoffs  int    `json:"logical_handoffs"`
		SchemaBytes      int    `json:"schema_bytes"`
		InstructionBytes int    `json:"instruction_bytes"`
		RequestBytes     int    `json:"request_bytes"`
		ResponseBytes    int    `json:"response_bytes"`
		ModelTokens      *int   `json:"model_tokens"`
		ModelTurns       *int   `json:"model_turns"`
	}{Kind: "scripted_mcp_review_revision", LogicalHandoffs: 4, SchemaBytes: len(schema), InstructionBytes: len(session.InitializeResult().Instructions)}
	// watch_agent is part of the advertised schema and is not called in this handoff, so the review stays at nine tool calls.
	call := func(name string, args map[string]any) json.RawMessage {
		t.Helper()
		params := &mcp.CallToolParams{Name: name, Arguments: args}
		request, _ := json.Marshal(params)
		metrics.RequestBytes += len(request)
		metrics.ToolCalls++
		result, err := session.CallTool(ctx, params)
		if err != nil || result.IsError {
			t.Fatalf("%s failed: %v", name, err)
		}
		response, _ := json.Marshal(result.StructuredContent)
		metrics.ResponseBytes += len(response)
		var output struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(response, &output); err != nil {
			t.Fatal(err)
		}
		return output.Data
	}
	read := func(actor, key, id, body string) {
		t.Helper()
		data := call("list_messages", map[string]any{"actor": actor, "capability": key, "message_id": id})
		var page MessagePage
		if err := json.Unmarshal(data, &page); err != nil || len(page.Messages) != 1 || page.Messages[0].Body != body {
			t.Fatal("exact message body missing", err)
		}
	}
	body := "Review this cache design: receipt metadata is cached after each read. The journal is authoritative, and other processes can acknowledge messages. Identify one correctness risk and a concrete fix."
	data := call("send_message", map[string]any{"actor": author.ID, "capability": authorKey, "to": reviewer.ID, "body": body})
	var initial MessageReceipt
	if err := json.Unmarshal(data, &initial); err != nil {
		t.Fatal(err)
	}
	requestID := initial.ID
	if _, err := model.UUID(requestID); err != nil {
		t.Fatal("send omitted a generated ID", err)
	}
	read(reviewer.ID, reviewerKey, requestID, body)
	parent := requestID
	for i, text := range []string{
		"Risk: another process can ACK a message while the cache still says unread. Fix: invalidate through a durable journal revision before reusing cached metadata.",
		"Revision: exact-ID reads consult the canonical record directly. General inbox reads remain authoritative and bounded; no stale receipt cache is introduced.",
		"Accepted: the revision removes the stale-cache risk while preserving exact reply correlation. Keep a regression test for cross-process acknowledgements.",
	} {
		actor, key, recipient, recipientKey := reviewer.ID, reviewerKey, author.ID, authorKey
		if i == 1 {
			actor, key, recipient, recipientKey = author.ID, authorKey, reviewer.ID, reviewerKey
		}
		data := call("reply_message", map[string]any{"actor": actor, "capability": key, "message_id": parent, "body": text})
		var receipt MessageReceipt
		if err := json.Unmarshal(data, &receipt); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "body") {
			t.Fatal("mutation receipt echoed substantive content")
		}
		parent = receipt.ID
		read(recipient, recipientKey, parent, text)
	}
	call("ack_message", map[string]any{"actor": author.ID, "capability": authorKey, "message_id": parent})
	if metrics.ToolCalls != 9 {
		t.Fatalf("unexpected protocol overhead: %d calls", metrics.ToolCalls)
	}
	if metrics.ResponseBytes > 6*1024 {
		t.Fatalf("review workflow exceeded response budget: %d bytes", metrics.ResponseBytes)
	}
	// tools/list was 7951 bytes under the 8 KiB gate before watch_agent.
	// 9213 is that list plus the one-shot tool and the notice kind on list_messages.
	// 10341 includes set_task; 10872 adds caller marking, sent filters/preview,
	// and 73 bytes of alias guidance without alias schema properties.
	// 10910 adds one optional discovery skip count (+38 bytes, no healthy payload bytes).
	// 10942 adds the optional list_messages unreadable count, like skipped_sessions
	// (+32 bytes, no healthy payload bytes).
	// 11350 adds state, to, to_name and parent_acknowledged to the message
	// receipt output schema and state and to_name to the message view (+408 bytes).
	// 11816 names the required keys in each description, so Codex, which shows no
	// argument schema, can build a first call without a repair step (+466 bytes).
	// 11946 tells a receiver that native delivery owns a deferred body, and to
	// ack_message a shortened one it saw, then read it by message_id, in the
	// list_messages description (+130 bytes).
	// 11957 says in the list_agents description that updated_at is local time
	// with an offset (+11 bytes).
	// 12069 adds the optional approval_since to the list_agents rows and one
	// sentence about state approval to its description (+112 bytes).
	// 12293 adds the optional warnings to the send, reply and ack results and
	// approval_held to the list_agents rows (+224 bytes).
	// 12334 adds one clause to the list_agents description: a busy row with an old
	// updated_at may be idle (+41 bytes).
	// 12491 adds the optional include_idle input and the optional hidden_idle count
	// to list_agents, and one sentence in its description (+157 bytes).
	// 12170 omits raw transport status and trims the discovery rows and description.
	// 12289 adds the optional history (a list of objects with at and event) and
	// held_for to the sent messages of list_messages (+119 bytes).
	// 12300 adds the optional unavailable flag to the list_agents rows.
	// 12330 adds the optional last_turn value to the list_agents rows (+30 bytes).
	if metrics.SchemaBytes > 12330 {
		t.Fatalf("tool schemas exceeded budget: %d bytes", metrics.SchemaBytes)
	}
	encoded, _ := json.Marshal(metrics)
	t.Log(string(encoded))

	t.Run("sent_preview", func(t *testing.T) {
		measure := func(preview bool) (int, int) {
			t.Helper()
			args := map[string]any{"actor": author.ID, "capability": authorKey, "sent": true}
			if preview {
				args["to"], args["preview"] = reviewer.ID, true
			}
			params := &mcp.CallToolParams{Name: "list_messages", Arguments: args}
			request, _ := json.Marshal(params)
			result, err := session.CallTool(ctx, params)
			if err != nil || result.IsError {
				t.Fatal("sent cost call failed", err)
			}
			response, _ := json.Marshal(result.StructuredContent)
			var output Output[MessagePage]
			if err := json.Unmarshal(response, &output); err != nil || len(output.Data.Messages) != 2 {
				t.Fatal("sent cost fixture lost messages", err)
			}
			for _, message := range output.Data.Messages {
				if (message.Preview != "") != preview || len(message.Preview) > 80 || message.Body != "" {
					t.Fatal("sent preview changed the default body contract")
				}
			}
			return len(request), len(response)
		}
		plainRequest, plainResponse := measure(false)
		previewRequest, previewResponse := measure(true)
		t.Logf("sent_preview: messages=2 default_request_bytes=%d default_response_bytes=%d to_preview_request_delta=%d preview_response_delta=%d", plainRequest, plainResponse, previewRequest-plainRequest, previewResponse-plainResponse)
	})

	t.Run("discovery", func(t *testing.T) {
		// Eleven agents across all built-in kinds, including the two above.
		for i := range 9 {
			kind := []string{"claude", "codex", "cursor"}[i%3]
			var endpoint *model.Endpoint
			if kind == "claude" {
				endpoint = &model.Endpoint{Path: "/fixture/not-a-real-socket"}
			}
			if _, _, err := store.Register(kind, fmt.Sprintf("00000000-0000-4000-8000-%012d", 200+i), "/workspace/project", endpoint); err != nil {
				t.Fatal(err)
			}
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatal("discovery call failed", err)
		}
		response, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var output Output[[]bus.AgentInfo]
		if err := json.Unmarshal(response, &output); err != nil || len(output.Data) != 11 {
			t.Fatalf("discovery must include eleven typed rows: %s %v", response, err)
		}
		// Includes the data envelope and activity timestamps. Transport details
		// belong in diagnostics, not in every discovery row or its schema.
		checkDefaultOffWakeRows(t, output.Data)
		if len(response) > 150*len(output.Data) {
			t.Fatalf("discovery exceeded 150 bytes/agent: %d bytes for %d agents", len(response), len(output.Data))
		}
		// SDK/spec compatibility mirrors the JSON into text. Report the full
		// result too, rather than presenting single-channel bytes as wire cost.
		wire, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		textBytes := 0
		for _, content := range result.Content {
			if text, ok := content.(*mcp.TextContent); ok {
				textBytes += len(text.Text)
			}
		}
		t.Logf("discovery: agents=%d response_bytes=%d bytes_per_agent=%.1f text_bytes=%d tool_result_bytes=%d schema_bytes=%d", len(output.Data), len(response), float64(len(response))/float64(len(output.Data)), textBytes, len(wire), len(schema))
		marked, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_agents", Arguments: map[string]any{"actor": author.ID, "capability": authorKey}})
		if err != nil || marked.IsError {
			t.Fatal("authenticated discovery cost call failed", err)
		}
		markedResponse, _ := json.Marshal(marked.StructuredContent)
		if len(markedResponse)-len(response) != len(`,"self":true`) || len(markedResponse) > 150*len(output.Data) {
			t.Fatal("self marking added more than one compact marker")
		}
		t.Logf("authenticated_discovery: response_bytes=%d delta=%d bytes_per_agent=%.1f", len(markedResponse), len(markedResponse)-len(response), float64(len(markedResponse))/float64(len(output.Data)))
	})
}

func checkDefaultOffWakeRows(t *testing.T, agents []bus.AgentInfo) {
	t.Helper()
	codex := 0
	for _, agent := range agents {
		if !strings.HasPrefix(agent.ID, "codex:") {
			continue
		}
		if agent.IdleWake == nil || *agent.IdleWake {
			t.Fatal("default-off Codex discovery omitted false idle_wake")
		}
		codex++
	}
	if codex != 3 {
		t.Fatal("discovery fixture lost its three Codex sessions")
	}
}
