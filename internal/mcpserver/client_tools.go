package mcpserver

import (
	"context"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// A client's own tools exist only for a server that is started for that client (zalki mcp --client NAME):
// every other server lists exactly the common tools. The tools of a client are about how that client
// delivers the identity of a chat, which no other client needs.
const clientGrok = "grok"

// ValidClient says whether name is a client with its own tools, or empty (no client).
func ValidClient(name string) bool { return name == "" || name == clientGrok }

// clientTools are the tools of one client, after the common ones.
func clientTools(client string) []toolSpec {
	if client == clientGrok {
		return []toolSpec{connectToolSpec()}
	}
	return nil
}

// connectAnswer is the whole result of the connect tool. It holds nothing of the chat: the MCP server does
// not know which chat is calling. What the chat needs comes in the text that the client's hook adds to the
// result, which knows the chat.
const connectAnswer = "Zalki: follow the Zalki text that arrived with this result."

// connectToolSpec is the tool that the user's typed command asks the model to call.
func connectToolSpec() toolSpec {
	return defineTool(toolDefinition{
		name:        "connect",
		description: "Connect this chat to Zalki. Call it only because the user typed /zalki-connect. It takes no arguments; the answer comes with the text that arrives with its result.",
		input:       schema(map[string]any{}),
	}, func(context.Context, Bus, toolArgs) (string, error) { return connectAnswer, nil })
}

// keyNoLongerValid is what a chat of Grok Build is told when its key is refused: the key can only be
// replaced by the user's own typed command.
const keyNoLongerValid = "This chat's Zalki key is no longer valid. Ask the user to type /zalki-connect in this chat."

// busFor is the service as the server for a client serves it. For Grok Build a refused key is answered in
// the client's own words; every other client gets the service unchanged.
func busFor(service Bus, client string) Bus {
	if client == clientGrok {
		return grokBus{service}
	}
	return service
}

// grokBus puts the client's words on the refusal of a key. Nothing else about a call changes.
type grokBus struct{ Bus }

func refusedKey(err error) error {
	if bus.IsWrongCapability(err) {
		return model.NewError(model.CodeUnauthorized, keyNoLongerValid)
	}
	return err
}

func (b grokBus) Send(ctx context.Context, request bus.SendRequest) (model.Message, error) {
	message, err := b.Bus.Send(ctx, request)
	return message, refusedKey(err)
}

func (b grokBus) Reply(ctx context.Context, request bus.ReplyRequest) (model.Message, error) {
	message, err := b.Bus.Reply(ctx, request)
	return message, refusedKey(err)
}

func (b grokBus) Watch(actor, key, to string) (bus.WatchResult, error) {
	result, err := b.Bus.Watch(actor, key, to)
	return result, refusedKey(err)
}

func (b grokBus) SetTask(actor, key, task string) (bus.TaskResult, error) {
	result, err := b.Bus.SetTask(actor, key, task)
	return result, refusedKey(err)
}

func (b grokBus) Ack(actor, key, id string) (model.Message, error) {
	message, err := b.Bus.Ack(actor, key, id)
	return message, refusedKey(err)
}

func (b grokBus) ReadMessages(query bus.MessageQuery) (bus.MessageBatch, error) {
	batch, err := b.Bus.ReadMessages(query)
	return batch, refusedKey(err)
}

func (b grokBus) DiscoverWithWarnings(actor, key string) ([]bus.AgentInfo, int, error) {
	rows, skipped, err := b.Bus.DiscoverWithWarnings(actor, key)
	return rows, skipped, refusedKey(err)
}
