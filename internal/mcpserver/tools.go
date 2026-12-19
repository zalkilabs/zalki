package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
)

type toolArgs struct {
	Actor       string `json:"actor"`
	Capability  string `json:"capability"`
	To          string `json:"to"`
	MessageID   string `json:"message_id"`
	Body        string `json:"body"`
	History     bool   `json:"history,omitempty"`
	Sent        bool   `json:"sent,omitempty"`
	Preview     bool   `json:"preview,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	IncludeBody bool   `json:"include_body,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	Task        string `json:"task,omitempty"`
	IncludeIdle bool   `json:"include_idle,omitempty"`
}

// Each declaration owns its advertised contract, argument conveniences, and
// typed handler. Only this table registers tools and supplies middleware rules.
type toolDefinition struct {
	name, description string
	input             inputSchema
	readOnly          bool
	aliases           []argumentAlias
	hint              string
	// credentials says the tool needs a proof of who calls: the actor and
	// capability of the start text, or the identity the client gives the call.
	credentials bool
	// noKey is the whole refusal of a call that lacks them, when the client has its own words.
	noKey    string
	validate func(map[string]json.RawMessage) error
}

type toolSpec struct {
	toolDefinition
	register func(*mcp.Server, Bus)
}

type inputSchema struct {
	Type                 string         `json:"type"`
	Properties           map[string]any `json:"properties"`
	AdditionalProperties bool           `json:"additionalProperties"`
	Required             []string       `json:"required,omitempty"`
}

// Preserve the original schema's canonical map-key order on the wire.
func (s inputSchema) MarshalJSON() ([]byte, error) {
	value := map[string]any{"type": s.Type, "properties": s.Properties, "additionalProperties": s.AdditionalProperties}
	if len(s.Required) > 0 {
		value["required"] = s.Required
	}
	return json.Marshal(value)
}

func schema(properties map[string]any, required ...string) inputSchema {
	return inputSchema{Type: "object", Properties: properties, Required: required}
}

func defineTool[T any](definition toolDefinition, call func(context.Context, Bus, toolArgs) (T, error)) toolSpec {
	return defineToolOutput(definition, call, toolOutput[T])
}

func defineToolOutput[T, O any](definition toolDefinition, call func(context.Context, Bus, toolArgs) (T, error), wrap func(Bus, T, error) O) toolSpec {
	return toolSpec{toolDefinition: definition, register: func(server *mcp.Server, service Bus) {
		tool := &mcp.Tool{Name: definition.name, Description: definition.description, InputSchema: definition.input}
		if definition.readOnly {
			tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true}
		}
		// Clients require concrete output schemas; interface{} produces a boolean schema.
		addToolOutput(server, service, tool, func(ctx context.Context, args toolArgs) (T, error) {
			return call(ctx, service, args)
		}, wrap)
	}}
}

func stringField(description string) map[string]string {
	return map[string]string{"type": "string", "description": description}
}

// withIncludeIdle adds the include_idle property of list_agents.
func withIncludeIdle(properties map[string]any) map[string]any {
	properties["include_idle"] = map[string]any{"type": "boolean"}
	return properties
}

// listedAgents leaves out the idle sessions of unknown liveness unless the caller
// asked for them, and counts what it left out.
func listedAgents(ctx context.Context, service Bus, args toolArgs, rows []bus.AgentInfo, skipped int, err error) (discoveryResult, error) {
	hidden := 0
	if err == nil {
		rows = withFailedTurns(service, args.Actor, args.Capability, rows)
		if !args.IncludeIdle {
			rows, hidden = service.SessionLimits().HideIdleRows(rows, clock())
		}
		rows = withLoadedChats(ctx, service, rows)
	}
	return discoveryResult{agents: rows, skipped: skipped, hidden: hidden}, err
}

func toolTable() []toolSpec {
	identity := func() map[string]any {
		return map[string]any{
			"actor":      stringField("Start text actor, if any."),
			"capability": stringField("Start text capability, if any; older are void."),
		}
	}
	send := identity()
	send["to"] = stringField("ID/name; plugin:UUID stores, no delivery")
	send["message_id"] = stringField("Optional UUID; supply before sending for retry safety.")
	send["body"] = stringField("Message text, 1..16384 UTF-8 bytes.")
	ack := identity()
	ack["message_id"] = stringField("ID in the [zalki message ID] header, not Boundary.")
	reply := identity()
	reply["message_id"] = stringField("Incoming ID from the [zalki message ID] header, not Boundary; outgoing ID is generated.")
	reply["body"] = send["body"]
	inbox := identity()
	inbox["cursor"] = stringField("Use next_cursor to continue a page with the same filters.")
	inbox["message_id"] = stringField("Optional exact message/receipt UUID; avoids an inbox scan.")
	inbox["include_body"] = map[string]any{"type": "boolean", "description": "Include history bodies; default summaries only."}
	inbox["history"] = map[string]any{"type": "boolean", "description": "All sent/received history; default unread inbox."}
	inbox["sent"] = map[string]any{"type": "boolean", "description": "Sent-only history and receipts, newest first."}
	inbox["to"] = stringField("Sent recipient ID or current unique name; requires sent:true.")
	inbox["preview"] = map[string]any{"type": "boolean", "description": "Sent preview: one line, ≤80 UTF-8 bytes; requires sent:true."}
	inbox["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Maximum records; default 5."}
	watch := identity()
	watch["to"] = stringField("ID or unique name.")
	task := identity()
	task["task"] = stringField("One line, ≤120 bytes. Empty clears.")
	return []toolSpec{
		defineToolOutput(toolDefinition{
			name:        "list_agents",
			description: "Discover agents. Registration does not prove a live terminal. idle_wake:false: cannot wake while idle. No liveness: unknown, not dead (Codex rows have none). No state: ready. idle_for: time since last activity, from 10 min, not on your own row. updated_at: last activity, local with offset, not a heartbeat. approval_since: permission wait start. task: self-claimed. Idle sessions of unknown liveness are hidden (hidden_idle); include_idle:true shows them. Self is marked by client identity, or by actor and capability together.",
			input:       schema(withIncludeIdle(identity())), readOnly: true,
			hint: " Omit credentials or provide actor and capability together to mark self.",
			validate: func(arguments map[string]json.RawMessage) error {
				_, actorGiven := arguments["actor"]
				_, keyGiven := arguments["capability"]
				if actorGiven || keyGiven {
					var actor, key string
					_ = json.Unmarshal(arguments["actor"], &actor)
					_ = json.Unmarshal(arguments["capability"], &key)
					if actor == "" || key == "" {
						return fmt.Errorf("actor and capability must both be nonempty when provided")
					}
				}
				return nil
			},
		}, func(ctx context.Context, service Bus, args toolArgs) (discoveryResult, error) {
			rows, skipped, err := service.DiscoverWithWarnings(args.Actor, args.Capability)
			return listedAgents(ctx, service, args, rows, skipped, err)
		}, discoveryOutput),
		defineTool(toolDefinition{
			name: "send_message", description: "Send a new agent message; never auto-resend. Needs to, body; actor, capability if given. message aliases body.",
			input: schema(send, "to", "body"), credentials: true,
			aliases: []argumentAlias{{"message", "body"}},
			hint:    " Use body for message text. message_id is optional; pass it to make retries safe.",
		}, func(ctx context.Context, service Bus, args toolArgs) (DeliveryReceipt, error) {
			return sentReceipt(service, args)(service.Send(ctx, bus.SendRequest{
				Actor: args.Actor, Capability: args.Capability,
				To: args.To, MessageID: args.MessageID, Body: args.Body,
			}))
		}),
		defineTool(toolDefinition{
			name: "reply_message", description: "Acknowledge and reply to the exact sender. Needs message_id, body; actor, capability if given. Same ID/body never resends; ACK persists if delivery fails. message aliases body; reply_to aliases message_id.",
			input: schema(reply, "message_id", "body"), credentials: true,
			aliases: []argumentAlias{{"message", "body"}, {"reply_to", "message_id"}}, validate: checkMessageID,
			hint: " message_id is the incoming message you are replying to; body is the reply. The outgoing ID is generated.",
		}, func(ctx context.Context, service Bus, args toolArgs) (DeliveryReceipt, error) {
			return replyReceipt(service, args)(service.Reply(ctx, bus.ReplyRequest{
				Actor: args.Actor, Capability: args.Capability,
				MessageID: args.MessageID, Body: args.Body,
			}))
		}),
		defineTool(toolDefinition{
			name: "ack_message", description: "Record receipt locally without sending a message. Needs message_id; actor, capability if given.",
			input: schema(ack, "message_id"), credentials: true, validate: checkMessageID,
		}, func(_ context.Context, service Bus, args toolArgs) (DeliveryReceipt, error) {
			return ackResult(service, args)
		}),
		defineTool(toolDefinition{
			name: "list_messages", description: "Unread inbox, sent:true history, or exact message_id. Needs no field but actor, capability if given. History omits bodies. Page with next_cursor. Fetch body_omitted by ID; body_deferred: native delivery owns this body; it is shown in your session when delivered. If you saw it shortened, ack_message it, then read it by message_id.",
			input: schema(inbox), credentials: true, readOnly: true, validate: checkMessageID,
		}, func(_ context.Context, service Bus, args toolArgs) (MessagePage, error) {
			messages, err := service.ReadMessages(bus.MessageQuery{
				Actor: args.Actor, Capability: args.Capability,
				History: args.History, Limit: args.Limit,
				Sent: args.Sent, To: args.To, Preview: args.Preview,
				MessageID: args.MessageID, IncludeBody: args.IncludeBody, Cursor: args.Cursor,
			})
			return messagePage(messages, args.MessageID != "", args.Actor, sentNames(service, args, messages.Messages), service.UncertainDelivery), err
		}),
		defineTool(toolDefinition{
			name: "watch_agent", description: "Notice when an agent next finishes or ends. Default expiry 12h. Needs to and any actor or capability.",
			input: schema(watch, "to"), credentials: true,
		}, func(_ context.Context, service Bus, args toolArgs) (bus.WatchResult, error) {
			return localWatch(service.Watch(args.Actor, args.Capability, args.To))
		}),
		defineTool(toolDefinition{
			name: "set_task", description: "Set your own one-line task. Needs task; actor, capability if given. Empty clears. Unverified, omitted when empty, and not an address.",
			input: schema(task, "task"), credentials: true,
		}, func(_ context.Context, service Bus, args toolArgs) (bus.TaskResult, error) {
			return service.SetTask(args.Actor, args.Capability, args.Task)
		}),
	}
}
