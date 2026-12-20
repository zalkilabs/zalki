package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// replaceChats replaces old with next through the plan and the commit.
func replaceChats(t *testing.T, store Store, old, next, name string) {
	t.Helper()
	plan, err := store.PlanReplace(old, next, name)
	if err != nil {
		t.Fatalf("plan %s -> %s: %v", old, next, err)
	}
	if err := store.CommitReplace(plan, "terminal"); err != nil {
		t.Fatalf("commit %s -> %s: %v", old, next, err)
	}
}

// namedChat registers a chat that its client titled.
func namedChat(t *testing.T, store Store, kind, title string) model.Session {
	t.Helper()
	chat, _ := register(t, store, kind)
	if title != "" {
		if err := store.hookName(chat.ID, title); err != nil {
			t.Fatal(err)
		}
	}
	return chat
}

func replacementBytes(t *testing.T, store Store, old string) []byte {
	t.Helper()
	data, err := os.ReadFile(replacementFile(store, old))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestReplacementRoutesTheNameToTheNewChatAndRetiresTheOldOne(t *testing.T) {
	store := fixtureStore(t)
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	register(t, store, "claude")
	replaceChats(t, store, old.ID, next.ID, "")
	if got := resolvedID(t, store, "web-app"); got != next.ID {
		t.Fatalf("by name = %s, want %s", got, next.ID)
	}
	if got := resolvedID(t, store, "codex:web-app"); got != next.ID {
		t.Fatalf("by kind and name = %s, want %s", got, next.ID)
	}
	wantNameRefusal(t, nameResolveError(t, store, "claude:web-app"), model.CodeUnavailable, "no registered session named")
	retired, err := store.session(old.ID)
	if err != nil || !retired.Retired || retired.RetiredReason != "replaced" {
		t.Fatalf("old chat after replace: %+v %v", retired, err)
	}
	wantPrivate(t, replacementFile(store, old.ID), 0o600)
	var record replacement
	if err := json.Unmarshal(replacementBytes(t, store, old.ID), &record); err != nil || record.Old.ID != old.ID || record.New.ID != next.ID || record.Name != "web-app" || record.Proof != "terminal" || record.Schema != 1 {
		t.Fatalf("record: %+v %v", record, err)
	}
}

func TestReplacementWithANameGivenByTheOwner(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "claude")
	replaceChats(t, store, old.ID, next.ID, "desk-two")
	if got := resolvedID(t, store, "desk-two"); got != next.ID {
		t.Fatalf("by name = %s, want %s", got, next.ID)
	}
	shown, err := store.List()
	if err != nil || len(shown) != 1 || shown[0].ID != next.ID || shown[0].Name != "desk-two" || shown[0].NameSource != ownerNameSource {
		t.Fatalf("list: %+v %v", shown, err)
	}
	plain, _ := register(t, store, "codex")
	other, _ := register(t, store, "codex")
	for _, name := range []string{" a", "codex:desk", plain.ID} {
		if _, err := store.PlanReplace(plain.ID, other.ID, name); err == nil {
			t.Fatalf("name %q was accepted", name)
		}
	}
}

func TestAReplacedAddressIsRefusedWithTheDateAndWhereToSend(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	sender, key := register(t, store, "claude")
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	_, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "This chat was replaced on ")
	for _, want := range []string{`Send to "web-app" or to ` + next.ID + "."} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not say %q", err, want)
		}
	}
	record, _, _ := replacementOf(store, old.ID)
	if !strings.Contains(err.Error(), "on "+record.At[:10]+".") {
		t.Fatalf("refusal %q has not the stored date %q", err, record.At[:10])
	}
	if err := store.Update(next.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "Ask the owner for its new address.")
	if strings.Contains(err.Error(), next.ID) {
		t.Fatalf("refusal shows a chat that cannot be seen: %v", err)
	}
}

func TestAReplacedAddressStaysRefusedAfterItsRecordIsGone(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	path, err := store.sessionPath(old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "This chat was replaced")
	if got := resolvedID(t, store, "web-app"); got != next.ID {
		t.Fatalf("name = %s, want %s", got, next.ID)
	}
}

func TestAChatThatWasReplacedCannotSendOrReadItsInbox(t *testing.T) {
	store := fixtureStore(t)
	old, oldKey := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	_, _, _, err := store.ReserveMessage(SendRequest{Actor: old.ID, Capability: oldKey, To: next.ID, MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "This chat was replaced")
	if _, err := store.authenticate(old.ID, oldKey); !isReplacedRefusal(err) {
		t.Fatalf("authenticate = %v", err)
	}
}

func TestAReplyToAReplacedChatRecordsNothingAndDoesNotAcknowledge(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, _, to, key := registerPair(t, store, "codex", "cursor")
	next, _ := register(t, store, "codex")
	parent := model.Message{ID: newID(), From: from.ID, To: to.ID, Body: "ping", Status: model.StatusSubmitted}
	if err := store.saveMessage(parent); err != nil {
		t.Fatal(err)
	}
	replaceChats(t, store, from.ID, next.ID, "")
	before := messageCount(t, store)
	_, err := service.Reply(context.Background(), ReplyRequest{Actor: to.ID, Capability: key, MessageID: parent.ID, Body: "pong"})
	wantNameRefusal(t, err, model.CodeUnavailable, "This chat was replaced")
	if !isReplacedRefusal(err) {
		t.Fatalf("the refusal is not marked as replaced: %v", err)
	}
	if after := messageCount(t, store); after != before {
		t.Fatalf("messages %d -> %d: the refused reply was recorded", before, after)
	}
	if _, err := store.message(replyID(to.ID, parent.ID, "pong")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a reply record exists: %v", err)
	}
	stored, err := store.message(parent.ID)
	if err != nil || stored.AcknowledgedAt != "" {
		t.Fatalf("the parent was acknowledged: %+v %v", stored, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(store.dir, "flood")); len(entries) != 0 {
		t.Fatalf("flood quota was charged: %d files", len(entries))
	}
}

func messageCount(t *testing.T, store Store) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(store.dir, messagesDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return len(entries)
}

func TestWaitingMessagesOfTheOldChatAreSettledWhenItIsReplaced(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	send := func() model.Message {
		msg, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	elsewhere, _ := register(t, store, "cursor")
	kept, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: elsewhere.ID, MessageID: newID(), Body: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	open := send()
	pending := send()
	pending.Status, pending.Receipt = model.StatusPendingActivity, &model.Receipt{At: model.Timestamp(), Status: model.StatusPendingActivity}
	if err := store.saveMessage(pending); err != nil {
		t.Fatal(err)
	}
	final := send()
	if _, err := store.Finish(final.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(old.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	held := send()
	if held.Status != model.StatusApprovalBlocked {
		t.Fatalf("held message is %s", held.Status)
	}
	replaceChats(t, store, old.ID, next.ID, "")
	wantStatuses(t, store, map[string]model.DeliveryStatus{open.ID: model.StatusUnknownTimeout, pending.ID: model.StatusUnknownTimeout, final.ID: model.StatusSubmitted, held.ID: model.StatusNotSent})
	if other, err := store.message(kept.ID); err != nil || other.Status != kept.Status {
		t.Fatalf("a message for another chat was settled: %+v %v", other, err)
	}
	got, _ := store.message(open.ID)
	if got.Receipt == nil || got.Receipt.Error != model.ReplacedChatNote {
		t.Fatalf("open message receipt: %+v", got.Receipt)
	}
	retired, err := store.session(old.ID)
	if err != nil || retired.ApprovalHeld != 0 {
		t.Fatalf("held count after replace: %+v %v", retired, err)
	}
}

// wantStatuses checks the delivery status of each message, by ID.
func wantStatuses(t *testing.T, store Store, want map[string]model.DeliveryStatus) {
	t.Helper()
	for id, status := range want {
		got, err := store.message(id)
		if err != nil || got.Status != status {
			t.Fatalf("message %s is %s (%v), want %s", id, got.Status, err, status)
		}
	}
}

func TestAReceiptThatArrivesAfterTheReplacementDoesNotChangeTheOutcome(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	msg, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	replaceChats(t, store, old.ID, next.ID, "")
	finished, err := store.Finish(msg.ID, model.Receipt{At: model.Timestamp(), Status: model.StatusSubmitted})
	if err != nil || finished.Status != model.StatusUnknownTimeout || finished.Receipt.Error != model.ReplacedChatNote {
		t.Fatalf("finish after replace: %+v %v", finished, err)
	}
	stored, err := store.message(msg.ID)
	if err != nil || stored.Status != model.StatusUnknownTimeout {
		t.Fatalf("stored: %+v %v", stored, err)
	}
}

func TestAnOwnerNameFollowsTheReplacementAndItsFileIsNotEdited(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	nameChat(t, store, old.ID, "web-app")
	before, err := os.ReadFile(ownerNameFile(store, "web-app"))
	if err != nil {
		t.Fatal(err)
	}
	replaceChats(t, store, old.ID, next.ID, "")
	if got := resolvedID(t, store, "web-app"); got != next.ID {
		t.Fatalf("by name = %s, want %s", got, next.ID)
	}
	after, err := os.ReadFile(ownerNameFile(store, "web-app"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the owner name record changed: %v", err)
	}
	shown, err := store.List()
	if err != nil || len(shown) != 1 || shown[0].Name != "web-app" {
		t.Fatalf("list: %+v %v", shown, err)
	}
	plan, err := store.PlanNameRemoval("web-app")
	if err != nil || plan.ID != old.ID {
		t.Fatalf("removal plan: %+v %v", plan, err)
	}
	if err := store.CommitName(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	wantNameRefusal(t, nameResolveError(t, store, "web-app"), model.CodeUnavailable, "no registered session named")
}

func TestAChainOfReplacementsFollowsTheName(t *testing.T) {
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	first := namedChat(t, store, "codex", "web-app")
	second, _ := register(t, store, "codex")
	third, _ := register(t, store, "codex")
	fourth, _ := register(t, store, "codex")
	replaceChats(t, store, first.ID, second.ID, "")
	replaceChats(t, store, second.ID, third.ID, "")
	replaceChats(t, store, third.ID, fourth.ID, "")
	if got := resolvedID(t, store, "web-app"); got != fourth.ID {
		t.Fatalf("by name = %s, want %s", got, fourth.ID)
	}
	for _, address := range []string{first.ID, second.ID, third.ID} {
		_, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: address, MessageID: newID(), Body: "ping"})
		wantNameRefusal(t, err, model.CodeUnavailable, fourth.ID)
	}
	if _, err := store.PlanReplace(fourth.ID, first.ID, ""); err == nil {
		t.Fatal("a replaced chat took over again")
	}
	if _, err := store.PlanReplace(first.ID, fourth.ID, ""); err == nil {
		t.Fatal("a chat that was replaced by another was replaced again")
	}
}

func TestAChatWithAnUnfinishedReplacementCannotTakeOver(t *testing.T) {
	store, old, _, _ := crashedReplacement(t, "commit")
	other, _ := register(t, store, "codex")
	_, err := store.PlanReplace(other.ID, old.ID, "")
	wantNameRefusal(t, err, model.CodeConflict, "was replaced and cannot take over")
}

func TestAReplacementPlanNamesEachChatItsGenerationAndItsName(t *testing.T) {
	changes := map[string]func(store Store, old, next model.Session){
		"the old chat restarted":   func(store Store, old, _ model.Session) { restartChat(t, store, old) },
		"the new chat restarted":   func(store Store, _, next model.Session) { restartChat(t, store, next) },
		"the old chat was renamed": func(store Store, old, _ model.Session) { _ = store.hookName(old.ID, "renamed") },
	}
	for name, change := range changes {
		store := fixtureStore(t)
		old, _ := register(t, store, "codex")
		next, _ := register(t, store, "codex")
		plan, err := store.PlanReplace(old.ID, next.ID, "route")
		if err != nil {
			t.Fatal(err)
		}
		change(store, old, next)
		wantNameRefusal(t, store.CommitReplace(plan, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
		if _, statErr := os.Stat(replacementFile(store, old.ID)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s: a record was written", name)
		}
	}
}

func TestAThirdChatWithTheNameStopsTheReplacementAndListsIt(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	third := namedChat(t, store, "claude", "desk")
	_, err := store.PlanReplace(old.ID, next.ID, "desk")
	wantNameRefusal(t, err, model.CodeConflict, third.ID)
	nameChat(t, store, third.ID, "other-desk")
	_, err = store.PlanReplace(old.ID, next.ID, "other-desk")
	wantNameRefusal(t, err, model.CodeConflict, third.ID)
}

func TestANameThatAThirdChatGetsLaterMakesTheNameAmbiguous(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "desk")
	other, _ := register(t, store, "claude")
	if err := store.hookName(other.ID, "desk"); err != nil {
		t.Fatal(err)
	}
	wantNameRefusal(t, nameResolveError(t, store, "desk"), model.CodeConflict, "ambiguous session name")
	if _, err := store.PlanName(register2(t, store), "desk"); err == nil {
		t.Fatal("an owner name was given to a third chat with the same name")
	}
}

func register2(t *testing.T, store Store) string {
	t.Helper()
	chat, _ := register(t, store, "codex")
	return chat.ID
}

func TestTheNativeNameAndTheReplacementNameOfOneChatCountOnce(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next := namedChat(t, store, "codex", "desk")
	replaceChats(t, store, old.ID, next.ID, "desk")
	if got := resolvedID(t, store, "desk"); got != next.ID {
		t.Fatalf("by name = %s, want %s", got, next.ID)
	}
}

func TestReplacementPlanRefusals(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	gone, _ := register(t, store, "codex")
	if err := store.Update(gone.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, old, next string
		code            model.ErrorCode
		text            string
	}{
		{"itself", old.ID, old.ID, model.CodeInvalidInput, "cannot replace itself"},
		{"old is not an address", "nobody", next.ID, model.CodeInvalidIdentity, ""},
		{"old is unknown", "codex:" + model.NewUUID(), next.ID, model.CodeNotFound, "no registered session"},
		{"new is unknown", old.ID, "codex:" + model.NewUUID(), model.CodeNotFound, "no registered session"},
		{"new has retired", old.ID, gone.ID, model.CodeUnavailable, "has retired"},
	}
	for _, test := range tests {
		_, err := store.PlanReplace(test.old, test.next, "")
		if err == nil || (test.code != "" && model.ErrorCodeOf(err) != test.code) || !strings.Contains(err.Error(), test.text) {
			t.Fatalf("%s: error = %v (code %q)", test.name, err, model.ErrorCodeOf(err))
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(store.dir, replacementsDir)); len(entries) != 0 {
		t.Fatal("a refused plan wrote a record")
	}
}

func TestReplacingAChatThatHasRetiredWorks(t *testing.T) {
	store := fixtureStore(t)
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	if err := store.Update(old.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	plan, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil || plan.Old.State != string(model.StateRetired) {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	if err := store.CommitReplace(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	if got := resolvedID(t, store, "web-app"); got != next.ID {
		t.Fatalf("by name = %s", got)
	}
}

func TestTheSamePairAgainIsAlreadyDone(t *testing.T) {
	store := fixtureStore(t)
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	other, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	before := replacementBytes(t, store, old.ID)
	plan, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil || !plan.Done {
		t.Fatalf("again: %+v %v", plan, err)
	}
	if err := store.CommitReplace(plan, "terminal"); err != nil || !bytes.Equal(before, replacementBytes(t, store, old.ID)) {
		t.Fatalf("a plan that is done wrote again: %v", err)
	}
	if _, err := store.PlanReplace(old.ID, next.ID, "web-app"); err != nil {
		t.Fatalf("the same name again: %v", err)
	}
	_, err = store.PlanReplace(old.ID, next.ID, "another-name")
	wantNameRefusal(t, err, model.CodeConflict, "already replaced")
	_, err = store.PlanReplace(old.ID, other.ID, "")
	wantNameRefusal(t, err, model.CodeConflict, "already replaced by "+next.ID)
}

func TestReplacementCommitRefusesAPlanThatChanged(t *testing.T) {
	changes := map[string]func(store Store, old, next model.Session){
		"the old chat was renamed": func(store Store, old, _ model.Session) { _ = store.hookName(old.ID, "renamed") },
		"the new chat was renamed": func(store Store, _, next model.Session) { _ = store.hookName(next.ID, "renamed") },
		"the new chat restarted":   func(store Store, _, next model.Session) { restartChat(t, store, next) },
		"the old chat restarted":   func(store Store, old, _ model.Session) { restartChat(t, store, old) },
		"the old chat retired": func(store Store, old, _ model.Session) {
			_ = store.Update(old.ID, model.StateRetired, true)
		},
		"a third chat took the name": func(store Store, _, _ model.Session) {
			c, _ := register(t, store, "claude")
			_ = store.hookName(c.ID, "web-app")
		},
		"the new chat gave up its name": func(store Store, _, next model.Session) { _ = store.hookName(next.ID, "") },
	}
	for name, change := range changes {
		store := fixtureStore(t)
		old := namedChat(t, store, "codex", "web-app")
		next := namedChat(t, store, "codex", "desk-two")
		plan, err := store.PlanReplace(old.ID, next.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		change(store, old, next)
		err = store.CommitReplace(plan, "terminal")
		if name == "a third chat took the name" {
			wantNameRefusal(t, err, model.CodeConflict, "is already used by")
		} else {
			wantNameRefusal(t, err, model.CodeConflict, "Something changed. Nothing was done.")
		}
		if _, statErr := os.Stat(replacementFile(store, old.ID)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s: a record was written", name)
		}
	}
}

func restartChat(t *testing.T, store Store, chat model.Session) {
	t.Helper()
	var endpoint *model.Endpoint
	if chat.Kind == "claude" {
		endpoint = &model.Endpoint{Path: "/fixture/not-a-real-socket"}
	}
	if _, _, err := store.Register(chat.Kind, chat.NativeID, chat.CWD, endpoint); err != nil {
		t.Fatal(err)
	}
}

func TestACrashAfterTheRecordIsFinishedByTheNextCommitAndByPrune(t *testing.T) {
	for _, finish := range []string{"commit", "prune"} {
		store, old, next, msg := crashedReplacement(t, finish)
		finishCrashedReplacement(t, store, finish, old, next)
		retired, err := store.session(old.ID)
		if err != nil || !retired.Retired || retired.RetiredReason != replacedReason {
			t.Fatalf("%s: old chat: %+v %v", finish, retired, err)
		}
		settled, err := store.message(msg.ID)
		if err != nil || settled.Status != model.StatusUnknownTimeout {
			t.Fatalf("%s: message: %+v %v", finish, settled, err)
		}
	}
}

// crashedReplacement leaves a replacement whose record is written and
// nothing else is done: the old chat is not retired and its message waits.
func crashedReplacement(t *testing.T, finish string) (Store, model.Session, model.Session, model.Message) {
	t.Helper()
	store := fixtureStore(t)
	sender, key := register(t, store, "claude")
	old := namedChat(t, store, "codex", "web-app")
	next, _ := register(t, store, "codex")
	msg, _, _, err := store.ReserveMessage(SendRequest{Actor: sender.ID, Capability: key, To: old.ID, MessageID: newID(), Body: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReplacement(store, plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	if got := resolvedID(t, store, "web-app"); got != next.ID {
		t.Fatalf("%s: by name = %s", finish, got)
	}
	listed, _ := store.List()
	if hasSession(listed, old.ID) || !hasSession(listed, next.ID) {
		t.Fatalf("%s: the old chat is still listed or the new one is not", finish)
	}
	return store, old, next, msg
}

// finishCrashedReplacement finishes the work with the same replacement or
// with prune.
func finishCrashedReplacement(t *testing.T, store Store, finish string, old, next model.Session) {
	t.Helper()
	if finish == "prune" {
		if err := store.locked(func() error { return repairReplacements(store) }); err != nil {
			t.Fatal(err)
		}
		return
	}
	again, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil || !again.Done {
		t.Fatalf("plan after the crash: %+v %v", again, err)
	}
	if err := store.CommitReplace(again, "terminal"); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsTheReplacementsAndFinishesThem(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	plan, err := store.PlanReplace(old.ID, next.ID, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReplacement(store, plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	before := replacementBytes(t, store, old.ID)
	if _, err := store.Prune(false, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, replacementBytes(t, store, old.ID)) {
		t.Fatal("prune changed the replacement record")
	}
	retired, err := store.session(old.ID)
	if err != nil || !retired.Retired || retired.RetiredReason != replacedReason {
		t.Fatalf("prune left the old chat as it was: %+v %v", retired, err)
	}
}

func TestAReplacedChatThatIsRegisteredAgainIsRefusedAndNothingChanges(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "")
	before := sessionBytes(t, store, old.ID)
	_, _, err := store.Register(old.Kind, old.NativeID, old.CWD, nil)
	wantNameRefusal(t, err, model.CodeUnavailable, "This chat was replaced")
	if !bytes.Equal(before, sessionBytes(t, store, old.ID)) {
		t.Fatal("the registration changed the record")
	}
	if needsStart(store, old.ID) {
		t.Fatal("a replaced chat is started again by its first prompt")
	}
}

func TestAPromptDoesNotReactivateAReplacedChat(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "cursor")
	next, _ := register(t, store, "cursor")
	replaceChats(t, store, old.ID, next.ID, "")
	before := sessionBytes(t, store, old.ID)
	err := cursorHost(store, old.ID, "UserPromptSubmit").ApplyLifecycle(func(model.SessionView) (agent.LifecycleChange, error) {
		return agent.LifecycleChange{Transition: agent.TransitionPromptReactivate}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	retired, err := store.session(old.ID)
	if err != nil || !retired.Retired || retired.RetiredReason != replacedReason {
		t.Fatalf("after the prompt: %+v %v", retired, err)
	}
	_ = before
	// A chat that is retired for another reason is still reactivated by a prompt.
	other, _ := register(t, store, "cursor")
	if err := store.Update(other.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	if err := cursorHost(store, other.ID, "UserPromptSubmit").ApplyLifecycle(func(model.SessionView) (agent.LifecycleChange, error) {
		return agent.LifecycleChange{Transition: agent.TransitionPromptReactivate}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if again, err := store.session(other.ID); err != nil || again.Retired {
		t.Fatalf("an ordinary retired chat stayed retired: %+v %v", again, err)
	}
}

func TestReplacementRecordsAreStrictAndPrivateAndBadOnesAreSkippedAndCounted(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "desk")
	damage := map[string]func(good []byte) []byte{
		"unknown field": func(good []byte) []byte {
			return bytes.Replace(good, []byte(`"schema"`), []byte(`"extra":1,"schema"`), 1)
		},
		"unsupported schema": func(good []byte) []byte { return bytes.Replace(good, []byte(`"schema": 1`), []byte(`"schema": 2`), 1) },
		"truncated":          func(good []byte) []byte { return good[:len(good)/2] },
		"empty":              func([]byte) []byte { return nil },
		"oversized": func(good []byte) []byte {
			return append(bytes.TrimRight(good, "\n"), bytes.Repeat([]byte(" "), maxReplacementFileBytes)...)
		},
		"the same chat on both sides": func(good []byte) []byte {
			var record replacement
			if err := json.Unmarshal(good, &record); err != nil {
				t.Fatal(err)
			}
			record.New = record.Old
			changed, err := json.MarshalIndent(record, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			return changed
		},
		"a bad name": func(good []byte) []byte {
			return bytes.Replace(good, []byte(`"name": "other-`), []byte(`"name": " other-`), 1)
		},
	}
	for name, change := range damage {
		chat, _ := register(t, store, "codex")
		replaceChats(t, store, chat.ID, next.ID, "other-"+strings.ReplaceAll(name, " ", "-"))
		path := replacementFile(store, chat.ID)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := change(raw)
		if bytes.Equal(changed, raw) {
			t.Fatalf("%s: the damage changed nothing", name)
		}
		if err := os.WriteFile(path, changed, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A record in the file of another chat is not valid either.
	if err := os.WriteFile(filepath.Join(store.dir, replacementsDir, "codex_"+model.NewUUID()+".json"), replacementBytes(t, store, old.ID), 0o600); err != nil {
		t.Fatal(err)
	}
	records, skipped, err := readReplacements(store)
	if err != nil || len(records) != 1 || skipped != len(damage)+1 {
		t.Fatalf("records %d skipped %d (want 1 and %d): %v", len(records), skipped, len(damage)+1, err)
	}
	if got := resolvedID(t, store, "desk"); got != next.ID {
		t.Fatalf("the good record stopped working: %s", got)
	}
}

func TestReplacementsFolderThatIsALinkOrNotPrivateIsRefused(t *testing.T) {
	for name, damage := range map[string]func(store Store){
		"link": func(store Store) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(store.dir, replacementsDir)); err != nil {
				t.Fatal(err)
			}
		},
		"open": func(store Store) {
			if err := os.Mkdir(filepath.Join(store.dir, replacementsDir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(store.dir, replacementsDir), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		store := fixtureStore(t)
		old, _ := register(t, store, "codex")
		next, _ := register(t, store, "codex")
		if err := os.MkdirAll(store.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		damage(store)
		if _, err := store.PlanReplace(old.ID, next.ID, ""); err == nil {
			t.Fatalf("%s: a plan was made in a folder that is not trusted", name)
		}
		plan := ReplacePlan{Old: ReplaceChat{ID: old.ID}, New: ReplaceChat{ID: next.ID}}
		if err := store.CommitReplace(plan, "terminal"); err == nil {
			t.Fatalf("%s: a commit was made in a folder that is not trusted", name)
		}
		if _, err := store.session(old.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestNoReplacementsFolderMeansNoReplacementsAndNoChange(t *testing.T) {
	store := fixtureStore(t)
	old := namedChat(t, store, "codex", "web-app")
	if got := resolvedID(t, store, "web-app"); got != old.ID {
		t.Fatalf("resolved %s", got)
	}
	if listed, err := store.List(); err != nil || len(listed) != 1 {
		t.Fatalf("list: %+v %v", listed, err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, replacementsDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading made the replacements folder: %v", err)
	}
}

func TestReplacementsIsInTheStateFolders(t *testing.T) {
	for _, folder := range stateFolders {
		if folder == replacementsDir {
			return
		}
	}
	t.Fatal("the doctor does not check the replacements folder")
}

func TestTwoCommandsReplacingOneChatLeaveExactlyOneWinner(t *testing.T) {
	store := fixtureStore(t)
	old := namedChat(t, store, "codex", "web-app")
	first, _ := register(t, store, "codex")
	second, _ := register(t, store, "codex")
	plans := make([]ReplacePlan, 2)
	for i, next := range []string{first.ID, second.ID} {
		var err error
		if plans[i], err = store.PlanReplace(old.ID, next, ""); err != nil {
			t.Fatal(err)
		}
	}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range plans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = store.CommitReplace(plans[i], "terminal")
		}()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("both or none won: %v and %v", errs[0], errs[1])
	}
	winner := first.ID
	if errs[0] != nil {
		winner = second.ID
	}
	if got := resolvedID(t, store, "web-app"); got != winner {
		t.Fatalf("by name = %s, want the winner %s", got, winner)
	}
}

func TestTwoCommandsOfTheSamePairWriteOneRecord(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	plan, err := store.PlanReplace(old.ID, next.ID, "desk")
	if err != nil {
		t.Fatal(err)
	}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = store.CommitReplace(plan, "terminal")
		}()
	}
	wg.Wait()
	// The loser sees the other command's record as a change, or as done.
	if errs[0] != nil && errs[1] != nil {
		t.Fatalf("neither command did it: %v and %v", errs[0], errs[1])
	}
	entries, err := os.ReadDir(filepath.Join(store.dir, replacementsDir))
	if err != nil || len(entries) != 1 {
		t.Fatalf("records: %d %v", len(entries), err)
	}
}

func TestAReplacementDoesNotChangeAnySessionRecordButTheOldOne(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	third, _ := register(t, store, "claude")
	beforeNext, beforeThird := sessionBytes(t, store, next.ID), sessionBytes(t, store, third.ID)
	replaceChats(t, store, old.ID, next.ID, "desk")
	if !bytes.Equal(beforeNext, sessionBytes(t, store, next.ID)) || !bytes.Equal(beforeThird, sessionBytes(t, store, third.ID)) {
		t.Fatal("a session record of another chat changed")
	}
}

// The owner resumes the old chat in its client: its hooks must not bring it back.
func TestHooksOfAReplacedChatDoNotRegisterOrReactivateIt(t *testing.T) {
	service, _, _ := startOnPromptService(t, true, true)
	oldNative, nextNative := model.NewUUID(), model.NewUUID()
	for _, native := range []string{oldNative, nextNative} {
		if _, err := startOnPromptHook(t, service, native, "SessionStart"); err != nil {
			t.Fatal(err)
		}
	}
	old, err := sessionOf(t, service, oldNative)
	if err != nil {
		t.Fatal(err)
	}
	next, err := sessionOf(t, service, nextNative)
	if err != nil {
		t.Fatal(err)
	}
	replaceChats(t, service.Store, old.ID, next.ID, "desk")
	before := sessionBytes(t, service.Store, old.ID)
	if _, err := startOnPromptHook(t, service, oldNative, "SessionStart"); err == nil {
		t.Fatal("a start of a replaced chat registered it again")
	}
	if _, err := startOnPromptHook(t, service, oldNative, "UserPromptSubmit"); err != nil {
		t.Fatalf("the prompt of a replaced chat failed the hook: %v", err)
	}
	if !bytes.Equal(before, sessionBytes(t, service.Store, old.ID)) {
		retired, _ := service.Store.session(old.ID)
		t.Fatalf("a hook changed the replaced chat: retired %v reason %q", retired.Retired, retired.RetiredReason)
	}
	if got := resolvedID(t, service.Store, "desk"); got != next.ID {
		t.Fatalf("by name = %s", got)
	}
}

func TestADryRunOfPruneFinishesNothing(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	plan, err := store.PlanReplace(old.ID, next.ID, "desk")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReplacement(store, plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	before := sessionBytes(t, store, old.ID)
	if _, err := store.Prune(true, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, sessionBytes(t, store, old.ID)) {
		t.Fatal("a dry run changed the old chat")
	}
}

func TestADonePlanIsRefusedWhenTheRecordChangedAfterItWasShown(t *testing.T) {
	store := fixtureStore(t)
	old, _ := register(t, store, "codex")
	next, _ := register(t, store, "codex")
	replaceChats(t, store, old.ID, next.ID, "desk")
	plan, err := store.PlanReplace(old.ID, next.ID, "")
	if err != nil || !plan.Done {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	record, _, err := replacementOf(store, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	record.At = "2020-01-01T00:00:00Z"
	encoded, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacementFile(store, old.ID), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	wantNameRefusal(t, store.CommitReplace(plan, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
}
