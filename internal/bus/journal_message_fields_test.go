package bus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
	"github.com/zalkilabs/zalki/internal/wal"
)

func writeExtendedMessage(t *testing.T, store Store, message model.Message) int {
	t.Helper()
	record := struct {
		storedPluginMessage
		Extra []string `json:"extra"`
	}{storedPluginMessage{Message: message, Binding: message.PluginBinding}, []string{"value"}}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dir, "messages", message.ID+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

func TestJournalMessageReadsIgnoreAdditionalFields(t *testing.T) {
	f := newOpenFixture(t)
	message := f.record(model.StatusSubmitted)
	size := writeExtendedMessage(t, f.store, message)
	if err := WithJournalRead(f.store, func(view JournalView) error {
		got, n, err := view.CurrentMessage(message.ID)
		if err != nil || !reflect.DeepEqual(got, message) || n != size {
			t.Errorf("current message or encoded size changed: got %d bytes, want %d (%v)", n, size, err)
		}
		inbox, outcome := view.NativeInboxMessage(f.target.ID, message.ID)
		if outcome != "ok" || inbox.ID != message.ID || inbox.Body != message.Body {
			t.Errorf("native inbox omitted a readable message: %s", outcome)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestJournalMessageReadsRejectUnsupportedSchema(t *testing.T) {
	f := newOpenFixture(t)
	message := f.record(model.StatusSubmitted)
	message.Schema++
	writeExtendedMessage(t, f.store, message)
	if err := WithJournalRead(f.store, func(view JournalView) error {
		if _, _, err := view.CurrentMessage(message.ID); !errors.Is(err, statefile.ErrInvalidFile) {
			t.Errorf("current message schema check: got %v", err)
		}
		if got, outcome := view.NativeInboxMessage(f.target.ID, message.ID); outcome != "denied" || got.Body != "" {
			t.Errorf("native inbox schema check: got %s", outcome)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExtendedMessageRetainsPluginBinding(t *testing.T) {
	store, to, _, message := pendingPluginFixture(t)
	message.Status = model.StatusSubmitted
	writeExtendedMessage(t, store, message)
	if err := WithJournalRead(store, func(view JournalView) error {
		got, _, err := view.CurrentMessage(message.ID)
		if err != nil || got.PluginBinding != message.PluginBinding {
			t.Errorf("current message lost its binding: %v", err)
		}
		if got, outcome := view.NativeInboxMessage(to.ID, message.ID); outcome != "unavailable" || got.Body != "" {
			t.Errorf("native inbox returned plugin mail: %s", outcome)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	native := message
	native.From = to.ID
	if err := store.locked(func() error { return store.saveMessage(native) }); !errors.Is(err, statefile.ErrInvalidData) {
		t.Errorf("native sender retained a plugin binding: %v", err)
	}
	message.PluginBinding = ""
	if err := store.locked(func() error { return store.saveMessage(message) }); !errors.Is(err, wal.ErrBatchConflict) {
		t.Errorf("rewrite cleared a binding: %v", err)
	}
}

func TestExtendedMessageRequiresAValidRecipient(t *testing.T) {
	f := newOpenFixture(t)
	message := f.record(model.StatusSubmitted)
	message.To = ""
	writeExtendedMessage(t, f.store, message)
	if err := WithJournalRead(f.store, func(view JournalView) error {
		if _, _, err := view.CurrentMessage(message.ID); err == nil {
			t.Error("read an extended record without a recipient")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
