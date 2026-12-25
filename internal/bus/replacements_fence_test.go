package bus

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

const countedKind = "countdeliver"

// countedAdapter is a client that reads its messages from hooks, and counts the
// transports that are started for it.
type countedAdapter struct {
	stubStartup
	sent *int
}

func (countedAdapter) Descriptor() agent.AdapterDescriptor {
	return agent.AdapterDescriptor{
		Kind: countedKind, Label: "Counted", HookEventKey: "hook_event_name", Hooks: agent.StandardEvents(false),
		ProcessNames: []string{"no-such-counted-client"}, OwnerRole: "client", Executable: "counted-test",
	}
}

func (countedAdapter) ReceiveCapabilities(model.Session) model.ReceiveCapabilities {
	return model.ReceiveCapabilities{Delivery: "next_hook", Inbox: model.InboxJournal, BusyDelivery: model.DeliveryNextHook, LifecycleHooks: true, HookDelivery: true}
}

func (a countedAdapter) Deliver(context.Context, model.Message, model.Session) model.Receipt {
	*a.sent++
	return model.NewReceipt(model.StatusPendingActivity)
}

func (countedAdapter) Health(agent.HealthHost, model.Session) (string, string) { return "deferred", "" }

// replacedPair is a sender, an old chat and a new chat of the counted client.
type replacedPair struct {
	service       Service
	sent          *int
	sender, key   string
	old, next     model.Session
	oldKey        string
	adapter       agent.Adapter
	reserveToOld  func(t *testing.T) (model.Message, model.Session)
	recordOnlyFor func(t *testing.T, name string)
}

func newReplacedPair(t *testing.T) replacedPair {
	t.Helper()
	sent := new(int)
	registry, err := agent.NewRegistry(countedAdapter{sent: sent})
	if err != nil {
		t.Fatal(err)
	}
	store := Store{dir: filepath.Join(t.TempDir(), "state"), registry: registry}
	p := replacedPair{service: Service{Store: store}, sent: sent}
	sender, key := register(t, store, countedKind)
	p.sender, p.key = sender.ID, key
	p.old, p.oldKey = register(t, store, countedKind)
	p.next, _ = register(t, store, countedKind)
	if p.adapter, err = registry.Lookup(countedKind); err != nil {
		t.Fatal(err)
	}
	p.reserveToOld = func(t *testing.T) (model.Message, model.Session) {
		t.Helper()
		msg, target, _, err := store.ReserveMessage(SendRequest{Actor: p.sender, Capability: p.key, To: p.old.ID, MessageID: newID(), Body: "ping"})
		if err != nil {
			t.Fatal(err)
		}
		return msg, target
	}
	p.recordOnlyFor = func(t *testing.T, name string) { t.Helper(); recordOnly(t, store, p.old, p.next, name) }
	return p
}

// recordOnly leaves the state of a crash right after the record of the replacement
// was written: the record is there, and the old chat is not retired.
func recordOnly(t *testing.T, store Store, old, next model.Session, name string) {
	t.Helper()
	plan, err := store.PlanReplace(old.ID, next.ID, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReplacement(store, plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	if v, err := store.session(old.ID); err != nil || v.Retired {
		t.Fatalf("the old chat is retired before the test starts: %+v %v", v, err)
	}
}

func TestARecordWithNoRetireStartsNoNewTransport(t *testing.T) {
	p := newReplacedPair(t)
	msg, target := p.reserveToOld(t)
	p.recordOnlyFor(t, "")
	result, err := p.service.deliverReserved(t.Context(), msg, target)
	if err != nil || result.Status != model.StatusNotSent || *p.sent != 0 {
		t.Fatalf("status %s, transports %d, err %v", result.Status, *p.sent, err)
	}
}

func TestAHookDeliveryAfterTheRecordGoesNoFurtherThanTheFirstReceipt(t *testing.T) {
	p := newReplacedPair(t)
	msg, _ := p.reserveToOld(t)
	p.recordOnlyFor(t, "")
	current, err := p.service.Store.session(p.old.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := deliverToTarget(t.Context(), &p.service, p.adapter, msg, current)
	if err != nil || !settledByReplacement(result) || *p.sent != 0 {
		t.Fatalf("status %s, transports %d, err %v", result.Status, *p.sent, err)
	}
}

func TestALateReceiptAfterTheRecordSettlesUnknownAndKeepsFinalOutcomes(t *testing.T) {
	p := newReplacedPair(t)
	store := p.service.Store
	waiting, _ := p.reserveToOld(t)
	unsent, _ := p.reserveToOld(t)
	final, _ := p.reserveToOld(t)
	if _, err := store.Finish(final.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted}); err != nil {
		t.Fatal(err)
	}
	p.recordOnlyFor(t, "")
	got, err := store.Finish(waiting.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted})
	if err != nil || !settledByReplacement(got) {
		t.Fatalf("a late success: %+v %v", got, err)
	}
	if got, err := store.Finish(unsent.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusNotSent, Error: "refused"}); err != nil || got.Status != model.StatusNotSent {
		t.Fatalf("a receipt that proves nothing was sent: %+v %v", got, err)
	}
	_, _ = store.Finish(final.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted})
	if kept, err := store.message(final.ID); err != nil || kept.Status != model.StatusSubmitted {
		t.Fatalf("a final outcome changed: %+v %v", kept, err)
	}
	kept, err := store.message(final.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := finishForReplacedChat(store, &kept, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted}); err != nil || settled {
		t.Fatalf("a message with a final outcome is settled again: %v %v", settled, err)
	}
}

func TestALateNativeApprovalAfterTheRecordMakesNoHold(t *testing.T) {
	p := newReplacedPair(t)
	msg, _ := p.reserveToOld(t)
	p.recordOnlyFor(t, "")
	result, err := p.service.holdTransportApproval(msg)
	if err != nil || result.Status != model.StatusNotSent || result.Held {
		t.Fatalf("a hold was made: %+v %v", result, err)
	}
	if v, err := p.service.Store.session(p.old.ID); err != nil || v.ApprovalHeld != 0 {
		t.Fatalf("held count: %+v %v", v, err)
	}
}

func TestAHookAfterTheRecordGetsNoQueuedMessages(t *testing.T) {
	p := newReplacedPair(t)
	store := p.service.Store
	msg, _ := p.reserveToOld(t)
	if _, err := store.Finish(msg.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusPendingActivity}); err != nil {
		t.Fatal(err)
	}
	p.recordOnlyFor(t, "")
	context, err := store.EmitPending(p.old.ID)
	if err != nil || context != "" {
		t.Fatalf("emitted %q, err %v", context, err)
	}
	if kept, err := store.message(msg.ID); err != nil || kept.Status != model.StatusPendingActivity || kept.AcknowledgedAt != "" {
		t.Fatalf("the queued message changed: %+v %v", kept, err)
	}
}

// treeSnapshot lists every file under dir with its size.
func treeSnapshot(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	files := map[string]int64{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[path] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestAPromptCannotRegisterAReplacedChatWhoseRowIsGone(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "cursor")
	next, _ := register(t, store, "cursor")
	replaceChats(t, store, old.ID, next.ID, "")
	path, err := store.sessionRecordPath(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, store.dir)
	if _, err := prepareHookRuntime(store, "cursor", old.ID, trustedPrompt(old.NativeID)); !errors.Is(err, errStaleHook) {
		t.Fatalf("a prompt of a replaced chat: %v", err)
	}
	after := treeSnapshot(t, store.dir)
	if len(after) != len(before) {
		t.Fatalf("the prompt wrote files: %v", after)
	}
	if _, err := store.session(old.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the row came back: %v", err)
	}
}

func TestAPromptWithAnUnreadableRecordRegistersNothing(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "cursor")
	next, _ := register(t, store, "cursor")
	replaceChats(t, store, old.ID, next.ID, "")
	path, err := store.sessionRecordPath(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	damageReplacement(t, store, old.ID)
	if _, err := prepareHookRuntime(store, "cursor", old.ID, trustedPrompt(old.NativeID)); err == nil || errors.Is(err, errStaleHook) {
		t.Fatalf("a prompt with an unreadable record: %v", err)
	}
	if _, err := store.session(old.ID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the row came back: %v", err)
	}
}

// damageReplacement makes the record of a replaced chat unreadable.
func damageReplacement(t *testing.T, store Store, id string) {
	t.Helper()
	if err := os.WriteFile(replacementFile(store, id), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestARecordThatCannotBeReadFencesItsChatAndNoOtherChat(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old, oldKey := register(t, store, "codex")
	next, nextKey := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	damageReplacement(t, store, old.ID)
	messages := messageCount(t, store)
	if _, err := store.authenticate(old.ID, oldKey); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("authenticate: %v", err)
	}
	if _, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"}); err == nil {
		t.Fatal("a message was reserved for a chat whose record cannot be read")
	}
	if _, _, err := store.Register(old.Kind, old.NativeID, old.CWD, nil); err == nil {
		t.Fatal("a chat whose record cannot be read registered again")
	}
	if messageCount(t, store) != messages {
		t.Fatal("a refused send left a message")
	}
	if _, err := store.authenticate(next.ID, nextKey); err != nil {
		t.Fatalf("another chat is fenced: %v", err)
	}
	if got := resolvedID(t, store, next.ID); got != next.ID {
		t.Fatalf("another chat resolves to %s", got)
	}
}

func TestAReplacementsFolderThatCannotBeTrustedFencesEveryChat(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	dir := filepath.Join(store.dir, replacementsDir)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := store.authenticate(sender.ID, key)
	if err == nil || !strings.Contains(err.Error(), replacementsDir) {
		t.Fatalf("authenticate: %v", err)
	}
	if _, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: next.ID, MessageID: newID(), Body: "ping"}); err == nil {
		t.Fatal("a message was reserved with a folder that cannot be trusted")
	}
}

func TestAnAddressThatIsNotOneMakesNoPath(t *testing.T) {
	store := fixtureStore(t)
	for _, id := range []string{"../x", "codex:../../x", "codex:" + strings.Repeat("a", 300), ""} {
		if _, _, err := replacementOf(store, id); err == nil {
			t.Fatalf("%q was read as an address", id)
		}
		if err := replaceFence(store, id); err != nil {
			t.Fatalf("the fence refused a bad address instead of its caller: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(store.dir, replacementsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read made the folder: %v", err)
	}
}

func TestANameThatLooksLikeAnAddressIsNeitherCarriedNorAdvertised(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old := namedChat(t, store, "codex", "claude:desk")
	next, _ := register(t, store, "codex")
	plan, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil || plan.Name != "" {
		t.Fatalf("plan name %q, err %v", plan.Name, err)
	}
	// A record from another writer can carry such a name, and the new chat can hold it too.
	if err := store.hookName(old.ID, "desk"); err != nil {
		t.Fatal(err)
	}
	if err := store.hookName(next.ID, "claude:desk"); err != nil {
		t.Fatal(err)
	}
	plan.Name = "claude:desk"
	if err := writeReplacement(store, plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "Send to "+next.ID+".")
	if strings.Contains(err.Error(), "claude:desk") {
		t.Fatalf("the refusal advertises a name that is an address: %v", err)
	}
}

func TestARefusalNamesOnlyASuccessorThatListAgentsShows(t *testing.T) {
	store := fixtureStore(t)
	store.sessionLimits = SessionLimits{HideIdleAfter: time.Hour}
	sender, key := register(t, store, "claude")
	old, _ := register(t, store, "codex")
	next := savedSession(t, store, "", 48*time.Hour)
	replaceChats(t, store, old.ID, next.ID, "desk")
	_, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "Ask the owner for its new address.")
	if strings.Contains(err.Error(), next.ID) || strings.Contains(err.Error(), "desk") {
		t.Fatalf("the refusal shows a successor that is hidden: %v", err)
	}
	store.sessionLimits = SessionLimits{}
	_, _, _, err = store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, `Send to "desk" or to `+next.ID+".")
}

func TestASendByNameToAChatWithAnUnreadableRecordChangesNothing(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	recordOnly(t, store, old, next, "")
	if err := store.Update(old.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	damageReplacement(t, store, old.ID)
	before := treeSnapshot(t, store.dir)
	_, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: "web-app", MessageID: newID(), Body: "ping"})
	if got := model.ErrorCodeOf(err); got != model.CodeUnavailable {
		t.Fatalf("a send by name: code %q, err %v", got, err)
	}
	if after := treeSnapshot(t, store.dir); !maps.Equal(before, after) {
		t.Fatalf("the send changed the state: %v", after)
	}
	if v, err := store.session(old.ID); err != nil || v.ApprovalHeld != 0 {
		t.Fatalf("a hold was made: %+v %v", v, err)
	}
}

func TestAPluginSendAfterTheRecordReservesNothingAndKeepsAReplay(t *testing.T) {
	p := newReplacedPair(t)
	p.service.Store.pluginDelivery = func(JournalView, string, model.Message) error { return nil }
	store := p.service.Store
	debits := 0
	p.service.PluginSend = func(JournalView, string, string, string, string, string) (func() error, string, error) {
		return func() error { debits++; return nil }, "revision", nil
	}
	p.service.Store = store
	request := PluginSendRequest{Installation: newID(), Name: "fixture", ClientMessageID: "first", To: p.old.ID, Body: "plugin text"}
	first, err := p.service.SendFromPlugin(t.Context(), request)
	if err != nil || debits != 1 {
		t.Fatalf("a send before the record: %+v, debits %d, %v", first, debits, err)
	}
	p.recordOnlyFor(t, "")
	if err := store.Update(p.old.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	before := treeSnapshot(t, store.dir)
	request.ClientMessageID = "second"
	if _, err := p.service.SendFromPlugin(t.Context(), request); model.ErrorCodeOf(err) != model.CodeUnavailable {
		t.Fatalf("a new send after the record: %v", err)
	}
	if after := treeSnapshot(t, store.dir); !maps.Equal(before, after) || debits != 1 {
		t.Fatalf("the send changed the state or debited: debits %d, %v", debits, after)
	}
	if v, err := store.session(p.old.ID); err != nil || v.ApprovalHeld != 0 {
		t.Fatalf("a hold was made: %+v %v", v, err)
	}
	request.ClientMessageID = "first"
	again, err := p.service.SendFromPlugin(t.Context(), request)
	if err != nil || again.ID != first.ID || debits != 1 {
		t.Fatalf("a replay: %+v, debits %d, %v", again, debits, err)
	}
}
