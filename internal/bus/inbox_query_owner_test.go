package bus

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestInboxQueryOwnerUsesCurrentStoreOptions(t *testing.T) {
	store, target, key, message := pendingPluginFixture(t)
	var originalLog, copiedLog bytes.Buffer
	originalChecks, copiedChecks := 0, 0
	original := store.With(WithLogger(slog.New(slog.NewTextHandler(&originalLog, nil))), WithPluginDelivery(func(JournalView, string, model.Message) error {
		originalChecks++
		return model.NewError(model.CodeUnauthorized, "fixture delivery denied")
	}))
	copied := original.With(WithLogger(slog.New(slog.NewTextHandler(&copiedLog, nil))), WithPluginDelivery(func(_ JournalView, root string, got model.Message) error {
		copiedChecks++
		if root != store.Dir() || got.ID != message.ID {
			t.Fatal("copied options received another message or root")
		}
		return nil
	}))
	query := MessageQuery{Actor: target.ID, Capability: key, MessageID: message.ID, IncludeBody: true}
	assertInboxOriginalOptions(t, original, query, &originalChecks, 1)
	if got, err := (&Service{Store: copied}).ReadMessages(query); err != nil || len(got.Messages) != 1 || got.Messages[0].ID != message.ID || copiedChecks != 1 {
		t.Fatal("the copied Store options were not used", err)
	}
	newUnreadableMessage(t, store, notJSONMessage)
	query.MessageID = ""
	if got, err := (&Service{Store: copied}).ReadMessages(query); err != nil || got.Unreadable != 1 || len(got.Messages) != 1 || copiedChecks != 2 {
		t.Fatal("copied scan did not preserve the readable message and diagnostic", err)
	}
	if originalLog.Len() != 0 || !strings.Contains(copiedLog.String(), "message.unreadable_skipped") {
		t.Fatal("the scan diagnostic used a stale Store logger")
	}
	assertInboxOriginalOptions(t, original, MessageQuery{Actor: target.ID, Capability: key, MessageID: message.ID}, &originalChecks, 2)
}

func assertInboxOriginalOptions(t *testing.T, store Store, query MessageQuery, checks *int, wantChecks int) {
	t.Helper()
	got, err := inboxReads(store).readMessages(query)
	if model.ErrorCodeOf(err) != model.CodeUnavailable || len(got.Messages) != 0 || *checks != wantChecks {
		t.Fatal("original options did not refuse the exact plugin message", err)
	}
}

func TestInboxQueryEntryParityAndNoConsumption(t *testing.T) {
	store := fixtureStore(t)
	from, key, to, toKey := registerPair(t, store, "cursor", "codex")
	history := make([]model.Message, 101)
	for i := range history {
		message := model.Message{ID: newID(), From: from.ID, To: to.ID, Body: fmt.Sprintf("unchanged query body %d", i), CreatedAt: fmt.Sprintf("2026-12-13T00:%02d:%02dZ", i/60, i%60), TargetGeneration: to.Generation, Status: model.StatusSubmitted}
		if err := store.saveMessage(message); err != nil {
			t.Fatal(err)
		}
		stored, err := store.message(message.ID)
		if err != nil {
			t.Fatal(err)
		}
		history[len(history)-1-i] = stored
	}
	message := history[0]
	service := &Service{Store: store}
	queries := []MessageQuery{
		{Actor: from.ID, Capability: key, History: true, IncludeBody: true, Limit: 100},
		{Actor: from.ID, Capability: key, History: true},
		{Actor: from.ID, Capability: key, Sent: true, To: to.ID, MessageID: message.ID},
		{Actor: to.ID, Capability: toKey, MessageID: message.ID, IncludeBody: true},
		{Actor: to.ID, Capability: toKey, Cursor: message.ID},
		{Actor: to.ID, Capability: toKey, Cursor: newID()},
		{Actor: from.ID, Capability: "wrong", Limit: -1},
		{Actor: from.ID, Capability: "wrong", To: to.ID},
		{Actor: from.ID, Capability: "wrong"},
	}
	// The first inbox read builds the unread markers; the next reads change nothing.
	if _, err := inboxReads(store).readMessages(MessageQuery{Actor: to.ID, Capability: toKey}); err != nil {
		t.Fatal(err)
	}
	before := journalSnapshot(t, store)
	for i, query := range queries {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			want, wantErr := service.ReadMessages(query)
			got, err := inboxReads(store).readMessages(query)
			assertInboxQueryResult(t, got, err, want, wantErr)
			items, err := rowsForQueryTest(store, query)
			if !reflect.DeepEqual(items, want.Messages) || inboxQueryError(err) != inboxQueryError(wantErr) {
				t.Fatal("the convenience query changed data or error mapping")
			}
		})
	}
	want, err := service.ReadMessages(queries[0])
	if err != nil || !want.More || !reflect.DeepEqual(want.Messages, history[:100]) {
		t.Fatal("history did not return the newest 100 full ordered body views", err)
	}
	got, err := historyForQueryTest(store, from.ID, key)
	if err != nil || !reflect.DeepEqual(got, want.Messages) {
		t.Fatal("the history convenience mapping changed", err)
	}
	if after := journalSnapshot(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("query entries changed the settled journal")
	}
}

func assertInboxQueryResult(t *testing.T, got MessageBatch, err error, want MessageBatch, wantErr error) {
	t.Helper()
	if !reflect.DeepEqual(got, want) || inboxQueryError(err) != inboxQueryError(wantErr) {
		t.Fatalf("query result mismatch: got=%+v err=%v want=%+v err=%v", got, err, want, wantErr)
	}
}

func inboxQueryError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(model.ErrorCodeOf(err)) + ":" + err.Error()
}

func TestInboxServiceReadRecoversPreparedJournal(t *testing.T) {
	for applied := range 4 {
		t.Run(strconv.Itoa(applied), func(t *testing.T) {
			checkInboxQueryRecoveryCut(t, applied)
		})
	}
	t.Run("malformed intent before authentication", checkInboxQueryMalformedIntent)
}

func checkInboxQueryRecoveryCut(t *testing.T, applied int) {
	t.Helper()
	store, session, batch, key := stagedLiveCommitWithKey(t)
	for _, put := range batch.Puts[:applied] {
		if err := fsutil.WriteAtomic(filepath.Join(store.Dir(), put.Path), put.Data); err != nil {
			t.Fatal(err)
		}
	}
	page, err := (&Service{Store: store}).ReadMessages(MessageQuery{Actor: session.ID, Capability: key})
	if err != nil || page.Messages == nil || len(page.Messages) != 0 {
		t.Fatal("Service query did not authenticate after journal recovery", err)
	}
	if got, err := store.session(session.ID); err != nil || got.State != model.StateBusy {
		t.Fatal("Service query did not recover the staged session", err)
	}
	if eventState(t, store).Count != 2 {
		t.Fatal("Service query did not complete the staged event")
	}
	if got := readCommitFile(t, filepath.Join(store.Dir(), batch.Puts[1].Path)); !bytes.Equal(got, batch.Puts[1].Data) {
		t.Fatal("recovery changed the staged event bytes")
	}
	if _, err := os.Lstat(filepath.Join(store.Dir(), "commits", "pending.json")); !os.IsNotExist(err) {
		t.Fatal("Service query left a prepared journal intent", err)
	}
}

func checkInboxQueryMalformedIntent(t *testing.T) {
	t.Helper()
	store, session, _, _ := stagedLiveCommitWithKey(t)
	if err := os.WriteFile(filepath.Join(store.Dir(), "commits", "pending.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	before := journalSnapshot(t, store)
	_, err := (&Service{Store: store}).ReadMessages(MessageQuery{Actor: session.ID, Capability: "wrong"})
	if err == nil || model.ErrorCodeOf(err) == model.CodeUnauthorized {
		t.Fatal("Service query bypassed recovery or authenticated first", err)
	}
	if after := journalSnapshot(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("malformed intent changed journal state")
	}
}
