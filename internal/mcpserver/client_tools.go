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
func clientTools(client string, start StartText) []toolSpec {
	if client == clientGrok {
		return []toolSpec{connectToolSpec(), listenToolSpec(start)}
	}
	return nil
}

// keylessCall is what a chat of Grok Build is told when it calls without a key, before anything is done
// with the call. Its start text gives no key, so it must not be sent to look for one: the hook of the
// refused call brings it, or the one lookup does.
const keylessCall = "This call needs your Zalki actor and capability. Never search files for a key. If no key follows this answer, call list_agents once with no arguments. If you get a key, retry the refused call once. If you still have no key, ask the user to type /zalki-connect in this chat."

// withClientWords puts the client's own refusal on the tools that need a key.
func withClientWords(client string, definitions []toolSpec) []toolSpec {
	if client != clientGrok {
		return definitions
	}
	for i := range definitions {
		if definitions[i].credentials && definitions[i].noKey == "" {
			definitions[i].noKey = keylessCall
		}
	}
	return definitions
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

// StartText turns a start code into the text that tells a chat how to start its wake helper.
type StartText func(startCode string) string

const listenNeedsKey = "Idle wake needs this chat's current Zalki actor and capability. Stop setup. Messages arrive at the next tool call. If the chat needs to repair its key, ask the user to type /zalki-connect."

// listenToolSpec starts or re-arms a helper after the chat supplies its own credentials.
func listenToolSpec(start StartText) toolSpec {
	return defineTool(toolDefinition{
		name:        "listen",
		credentials: true,
		noKey:       listenNeedsKey,
		description: "Get the command that starts your wake helper, so messages can wake this chat while it is idle. Needs actor and capability.",
		input: schema(map[string]any{
			"actor":      stringField("This chat's Zalki actor."),
			"capability": stringField("This chat's newest Zalki capability."),
		}, "actor", "capability"),
	}, func(_ context.Context, service Bus, args toolArgs) (string, error) {
		nonce, err := service.IssueListenNonce(args.Actor, args.Capability)
		if err != nil {
			return "", err
		}
		return start(nonce), nil
	})
}

// keyNoLongerValid is what a chat of Grok Build is told when its key is refused. A chat that was
// registered anew gets its new key from the hook that follows the refused call; any other key can only
// be replaced by the user's own typed command.
const keyNoLongerValid = "This chat's Zalki key is no longer valid. If a new key follows, call again with it. If not, ask the user to type /zalki-connect."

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

func (b grokBus) ShowFailedTurns(actor, key string, rows []bus.AgentInfo) []bus.AgentInfo {
	return withFailedTurns(b.Bus, actor, key, rows)
}

func (b grokBus) ShowLoadedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo {
	return withLoadedChats(ctx, b.Bus, rows)
}

func (b grokBus) ShowArchivedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo {
	return withArchivedChats(ctx, b.Bus, rows)
}

// failedTurnShower is implemented by a bus that can show a busy session as ready
// after a failed turn. Only list_agents asks it.
type failedTurnShower interface {
	ShowFailedTurns(actor, key string, rows []bus.AgentInfo) []bus.AgentInfo
}

// withFailedTurns shows the rows as the bus says, when it can. It changes nothing stored.
func withFailedTurns(service Bus, actor, key string, rows []bus.AgentInfo) []bus.AgentInfo {
	if shower, ok := service.(failedTurnShower); ok {
		return shower.ShowFailedTurns(actor, key, rows)
	}
	return rows
}

// loadedShower is implemented by a bus that can show a chat that its client
// says is not loaded as unable to wake. Only list_agents asks it.
type loadedShower interface {
	ShowLoadedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo
}

// withLoadedChats shows the rows as the bus says, when it can. It changes nothing stored.
func withLoadedChats(ctx context.Context, service Bus, rows []bus.AgentInfo) []bus.AgentInfo {
	if shower, ok := service.(loadedShower); ok {
		return shower.ShowLoadedChats(ctx, rows)
	}
	return rows
}

// archivedShower is implemented by a bus that can show a chat that its client
// proves was archived. Only list_agents asks it.
type archivedShower interface {
	ShowArchivedChats(ctx context.Context, rows []bus.AgentInfo) []bus.AgentInfo
}

// withArchivedChats shows the rows as the bus says, when it can. It changes nothing stored.
func withArchivedChats(ctx context.Context, service Bus, rows []bus.AgentInfo) []bus.AgentInfo {
	if shower, ok := service.(archivedShower); ok {
		return shower.ShowArchivedChats(ctx, rows)
	}
	return rows
}

// withChatFacts asks the clients about the chats of one listing: the loaded
// chats first, then the archived ones, both within one time limit. When the first
// question uses all of it, the second is not answered and its rows stay as they are.
func withChatFacts(ctx context.Context, service Bus, rows []bus.AgentInfo) []bus.AgentInfo {
	ctx = bus.WithQuestionBudget(ctx)
	return withArchivedChats(ctx, service, withLoadedChats(ctx, service, rows))
}

func (b grokBus) IssueListenNonce(actor, key string) (string, error) {
	nonce, err := b.Bus.IssueListenNonce(actor, key)
	if bus.IsWrongCapability(err) {
		return "", model.NewError(model.CodeUnauthorized, listenNeedsKey)
	}
	return nonce, err
}
