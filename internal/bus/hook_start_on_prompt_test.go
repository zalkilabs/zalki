package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

const startOnPromptKind = "startonprompt"

// startOnPromptAdapter is a client whose first prompt may start a chat: open says whether the client lists
// the chat now, as ForeignClient judges a start.
type startOnPromptAdapter struct {
	stubStartup
	starts bool
	open   *bool
	calls  *[]string
}

func (a startOnPromptAdapter) Descriptor() agent.AdapterDescriptor {
	return agent.AdapterDescriptor{
		Kind: startOnPromptKind, Label: "Start on prompt", HookEventKey: "hook_event_name", Hooks: agent.StandardEvents(false),
		ProcessNames: []string{"no-such-start-client"}, OwnerRole: "client", Executable: "start-test",
		Lifecycle: agent.Lifecycle{StartsOnPrompt: a.starts},
	}
}

func (startOnPromptAdapter) ReceiveCapabilities(model.Session) model.ReceiveCapabilities {
	return model.ReceiveCapabilities{Delivery: "next_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, LifecycleHooks: true, HookDelivery: true}
}

func (startOnPromptAdapter) Deliver(context.Context, model.Message, model.Session) model.Receipt {
	return model.NewReceipt(model.StatusPendingActivity)
}

func (startOnPromptAdapter) Health(agent.HealthHost, model.Session) (string, string) {
	return "deferred", ""
}

func (a startOnPromptAdapter) ForeignClient(event agent.HookInput, _ bool) []string {
	if event.Event == "SessionStart" && event.StartOnPrompt {
		*a.calls = append(*a.calls, "PromptAsStart")
	}
	*a.calls = append(*a.calls, event.Event)
	if event.Event == "SessionStart" && !*a.open {
		return []string{"not_listed"}
	}
	return nil
}

func (a startOnPromptAdapter) RegisterHook(agent.HookInput) (agent.HookRegistration, error) {
	return agent.HookRegistration{PreserveGeneration: true, KeepCredential: true}, nil
}

func startOnPromptService(t *testing.T, starts, open bool) (Service, *bool, *[]string) {
	t.Helper()
	calls := &[]string{}
	listed := &open
	registry, err := agent.NewRegistry(startOnPromptAdapter{starts: starts, open: listed, calls: calls})
	if err != nil {
		t.Fatal(err)
	}
	return Service{Store: Store{dir: filepath.Join(t.TempDir(), "state"), registry: registry}}, listed, calls
}

func startOnPromptHook(t *testing.T, service Service, native, event string) (string, error) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"hook_event_name": event, "session_id": native, "cwd": "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = service.Hook(context.Background(), startOnPromptKind, bytes.NewReader(input), &out)
	return out.String(), err
}

func sessionOf(t *testing.T, service Service, native string) (model.Session, error) {
	t.Helper()
	id, err := service.Store.sessionID(startOnPromptKind, native)
	if err != nil {
		t.Fatal(err)
	}
	return service.Store.session(id)
}

// The start was refused because the client had not listed the chat yet; the first prompt of the same chat,
// when the client lists it, registers it as a start does, and writes nothing of the start's reply.
func TestTheFirstPromptRegistersAChatWhoseStartWasRefused(t *testing.T) {
	service, open, calls := startOnPromptService(t, true, false)
	native := model.NewUUID()
	if out, err := startOnPromptHook(t, service, native, "SessionStart"); err != nil || out != "" {
		t.Fatal("a refused start wrote or failed", out, err)
	}
	if _, err := sessionOf(t, service, native); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused start registered the chat", err)
	}
	*open = true
	out, err := startOnPromptHook(t, service, native, "UserPromptSubmit")
	if err != nil || out != "" {
		t.Fatal("the prompt wrote the start's reply or failed", out, err)
	}
	session, err := sessionOf(t, service, native)
	if err != nil || session.Retired || session.Kind != startOnPromptKind || session.State != model.StateBusy {
		t.Fatal("the first prompt did not register the chat as busy", session.State, session.Retired, err)
	}
	if got := *calls; len(got) < 3 || got[len(got)-2] != "PromptAsStart" {
		t.Fatal("the prompt was not judged as a start by the adapter", got)
	}
}

func TestAPromptOfAChatThatTheClientDoesNotListRegistersNothing(t *testing.T) {
	service, _, _ := startOnPromptService(t, true, false)
	native := model.NewUUID()
	if _, err := startOnPromptHook(t, service, native, "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionOf(t, service, native); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a chat that is not listed was registered by its prompt", err)
	}
}

func TestAClientThatDoesNotAskForItNeverStartsOnAPrompt(t *testing.T) {
	service, _, calls := startOnPromptService(t, false, true)
	native := model.NewUUID()
	if _, err := startOnPromptHook(t, service, native, "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionOf(t, service, native); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a chat was registered by a prompt without the descriptor's word", err)
	}
	for _, event := range *calls {
		if event == "SessionStart" {
			t.Fatal("the adapter was asked about a start that was never made")
		}
	}
}

// A chat that ended and is resumed (its row was dropped, then written again) starts again at its prompt.
func TestThePromptOfAResumedChatRegistersItAnew(t *testing.T) {
	service, open, _ := startOnPromptService(t, true, true)
	native := model.NewUUID()
	if _, err := startOnPromptHook(t, service, native, "SessionStart"); err != nil {
		t.Fatal(err)
	}
	first, err := sessionOf(t, service, native)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := startOnPromptHook(t, service, native, "SessionEnd"); err != nil {
		t.Fatal(err)
	}
	if ended, err := sessionOf(t, service, native); err != nil || !ended.Retired {
		t.Fatal("the end did not retire the chat", err)
	}
	*open = true
	if _, err := startOnPromptHook(t, service, native, "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	again, err := sessionOf(t, service, native)
	if err != nil || again.Retired || again.ID != first.ID {
		t.Fatal("the prompt of a resumed chat did not register it again", again.Retired, err)
	}
}

// A chat that is registered and live is not started again by its prompts: its generation stays.
func TestAPromptOfARegisteredChatChangesNoStart(t *testing.T) {
	service, _, calls := startOnPromptService(t, true, true)
	native := model.NewUUID()
	if _, err := startOnPromptHook(t, service, native, "SessionStart"); err != nil {
		t.Fatal(err)
	}
	first, err := sessionOf(t, service, native)
	if err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if _, err := startOnPromptHook(t, service, native, "UserPromptSubmit"); err != nil {
		t.Fatal(err)
	}
	got, err := sessionOf(t, service, native)
	if err != nil || got.Generation != first.Generation {
		t.Fatal("a prompt of a live chat changed its generation", err)
	}
	for _, event := range *calls {
		if event == "SessionStart" {
			t.Fatal("a live chat's prompt was judged as a start")
		}
	}
}

// startJudgements counts how often core asked the adapter whether a hook starts a chat.
func startJudgements(calls []string) int {
	n := 0
	for _, event := range calls {
		if event == "SessionStart" {
			n++
		}
	}
	return n
}

func registeredChat(t *testing.T, service Service, native string) string {
	t.Helper()
	if _, err := startOnPromptHook(t, service, native, "SessionStart"); err != nil {
		t.Fatal(err)
	}
	id, err := service.Store.sessionID(startOnPromptKind, native)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A record that cannot be read is not a reason to start the chat again: the adapter is not asked and
// the record is left as it is.
func TestAPromptOfAChatWhoseRecordCannotBeReadStartsNothing(t *testing.T) {
	for name, damaged := range map[string]string{"not json": "not json\n", "cut off": `{"id":`} {
		t.Run(name, func(t *testing.T) { promptOfDamagedRecord(t, damaged) })
	}
}

func promptOfDamagedRecord(t *testing.T, damaged string) {
	t.Helper()
	service, _, calls := startOnPromptService(t, true, true)
	native := model.NewUUID()
	path, err := service.Store.sessionPath(registeredChat(t, service, native))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(damaged), 0600); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	_, _ = startOnPromptHook(t, service, native, "UserPromptSubmit")
	if startJudgements(*calls) != 0 {
		t.Fatal("a chat whose record cannot be read was judged as a start")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != damaged {
		t.Fatal("the prompt changed a record that cannot be read", err)
	}
}

// Only a prompt may start a chat at a later hook. The other hooks of a chat the client lists and core has
// not registered, or has retired, register nothing and revive nothing.
func TestOnlyAPromptStartsAChatAtALaterHook(t *testing.T) {
	for _, event := range []string{"Stop", "PostToolUse", "SessionEnd"} {
		t.Run("missing chat "+event, func(t *testing.T) { laterHookOfMissingChat(t, event) })
		t.Run("retired chat "+event, func(t *testing.T) { laterHookOfRetiredChat(t, event) })
	}
}

func laterHookOfMissingChat(t *testing.T, event string) {
	t.Helper()
	service, _, calls := startOnPromptService(t, true, true)
	native := model.NewUUID()
	_, _ = startOnPromptHook(t, service, native, event)
	if _, err := sessionOf(t, service, native); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a hook that is not a prompt registered the chat", err)
	}
	if startJudgements(*calls) != 0 {
		t.Fatal("a hook that is not a prompt was judged as a start")
	}
}

func laterHookOfRetiredChat(t *testing.T, event string) {
	t.Helper()
	service, _, calls := startOnPromptService(t, true, true)
	native := model.NewUUID()
	registeredChat(t, service, native)
	if _, err := startOnPromptHook(t, service, native, "SessionEnd"); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	_, _ = startOnPromptHook(t, service, native, event)
	if again, err := sessionOf(t, service, native); err != nil || !again.Retired {
		t.Fatal("a hook that is not a prompt revived a retired chat", err)
	}
	if startJudgements(*calls) != 0 {
		t.Fatal("a hook that is not a prompt was judged as a start")
	}
}
