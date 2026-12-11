package bus

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
)

func normalAdmissionHook(t *testing.T, b admissionBed, event, tool, prompt string) string {
	t.Helper()
	t.Setenv("GROK_SESSION_ID", b.chat.NativeID)
	t.Setenv("GROK_HOOK_EVENT", strings.ToLower(event))
	input := `{"hook_event_name":"` + event + `","session_id":"` + b.chat.NativeID + `","cwd":"/fixture","tool_name":"` + tool + `","prompt":"` + prompt + `"}`
	var out bytes.Buffer
	if err := b.service.Hook(t.Context(), "grok", strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}
func normalAdmissionClaim(t *testing.T, b admissionBed) string {
	t.Helper()
	first, err := b.send(t, newID(), "first message claims the key")
	if err != nil {
		t.Fatal(err)
	}
	out := normalAdmissionHook(t, b, "PostToolUse", "read_file", "")
	if !strings.Contains(out, first.ID) {
		t.Fatal("first ordinary hook missed its accepted message")
	}
	return normalAdmissionKey(t, out)
}
func normalAdmissionKey(t *testing.T, text string) string {
	t.Helper()
	found := regexp.MustCompile(`(?:private key|private capability) is ([0-9a-f-]{72})`).FindStringSubmatch(text)
	if found == nil {
		t.Fatal("the actual Grok hook did not issue a key")
	}
	return found[1]
}
func normalAdmissionName(t *testing.T, b admissionBed) {
	t.Helper()
	if err := b.store.locked(func() error {
		row, err := b.store.session(b.chat.ID)
		if err != nil {
			return err
		}
		row.Name = "normal-grok"
		return b.store.saveSession(row)
	}); err != nil {
		t.Fatal(err)
	}
}
func requireNormalAdmissionView(t *testing.T, b admissionBed, held bool) {
	t.Helper()
	rows, _, err := b.store.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.ID == b.chat.ID {
			if row.Unavailable != held {
				t.Fatalf("wrong availability marker: got=%t held=%t", row.Unavailable, held)
			}
			return
		}
	}
	t.Fatal("chat missing from the read-only roster")
}
func TestAdmissionNormalNamesAndIDBeforeAndAfterFirstKey(t *testing.T) {
	for _, claim := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_key", true: "after_key"}[claim], func(t *testing.T) {
			b := newAdmissionBed(t)
			normalAdmissionName(t, b)
			if claim {
				normalAdmissionClaim(t, b)
			}
			for _, to := range []string{b.chat.ID, "normal-grok", "grok:normal-grok"} {
				_, err := b.service.Send(t.Context(), SendRequest{Actor: b.sender.ID, Capability: b.senderKey, To: to, MessageID: newID(), Body: "normal incoming message"})
				if err != nil {
					t.Fatal("normal ID/name send refused", to, err)
				}
			}
			requireNormalAdmissionView(t, b, false)
		})
	}
}
func TestAdmissionNormalKeyRolloverHasNoHealthyRecordWrite(t *testing.T) {
	b := newAdmissionBed(t)
	key := normalAdmissionClaim(t, b)
	before := correctionAdmissionBytes(t, b.store)
	files := admissionFilesFor(b.store)
	writes := 0
	files.replace = func(path string, data []byte) error { writes++; return fsutil.WriteAtomic(path, data) }
	b.service.Store.admissionIO = &files
	if err := b.service.ObserveActivity(b.chat.ID, key); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatal("healthy key rollover rewrote admission", writes)
	}
	requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
}
func TestAdmissionNormalTypedRepairPreservesAvailabilityAndHolds(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "available", true: "held"}[held], func(t *testing.T) {
			b := newAdmissionBed(t)
			old := normalAdmissionClaim(t, b)
			if held {
				b.addChat(t, &b.owner)
			}
			normalAdmissionHook(t, b, "UserPromptSubmit", "", "/zalki-connect")
			next := normalAdmissionKey(t, normalAdmissionHook(t, b, "PostToolUse", "zalki__connect", ""))
			if next == old {
				t.Fatal("typed repair did not rotate the key")
			}
			before := correctionAdmissionBytes(t, b.store)
			if err := b.service.ObserveActivity(b.chat.ID, old); err == nil {
				t.Fatal("old key cleared admission")
			}
			requireAdmissionBytesUnchanged(t, before, correctionAdmissionBytes(t, b.store))
			_, err := b.send(t, newID(), "after typed repair before authenticated use")
			if held {
				requireAdmissionRefusal(t, err)
			} else if err != nil {
				t.Fatal("key-only repair made an available chat unavailable", err)
			}
			requireNormalAdmissionView(t, b, held)
		})
	}
}
func TestAdmissionNormalDamagedHashRemainsUnavailable(t *testing.T) {
	for _, hash := range []string{"", "not-a-hash", strings.Repeat("A", 64)} {
		t.Run(hash, func(t *testing.T) {
			b := newAdmissionBed(t)
			if err := b.store.locked(func() error {
				row, err := b.store.session(b.chat.ID)
				if err != nil {
					return err
				}
				row.KeyHash = hash
				return b.store.saveSession(row)
			}); err != nil {
				t.Fatal(err)
			}
			_, err := b.send(t, newID(), "damaged hash is not key rollover")
			requireAdmissionRefusal(t, err)
			requireNormalAdmissionView(t, b, true)
		})
	}
}
func TestAdmissionNormalOtherRulesRequireExactUse(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	r, err := files.read(admissionSubjectOf(b.chat))
	if err != nil {
		t.Fatal(err)
	}
	r.Build = "another-admission-rules-version"
	if err := files.write(r); err != nil {
		t.Fatal(err)
	}
	_, err = b.send(t, newID(), "unknown rules")
	requireAdmissionRefusal(t, err)
	if err := b.service.ObserveActivity(b.chat.ID, b.key); err != nil {
		t.Fatal(err)
	}
	if _, err := b.send(t, newID(), "after exact current-rules use"); err != nil {
		t.Fatal(err)
	}
	current, err := files.read(admissionSubjectOf(b.chat))
	if err != nil || current.Build != "grok-admission/1" {
		t.Fatal("rules are tied to the executable", current.Build, err)
	}
}

func TestAdmissionNormalInterruptedPublicationCannotGrantFromNewKey(t *testing.T) {
	b := newAdmissionBed(t)
	files := admissionFilesFor(b.store)
	r, err := files.read(admissionSubjectOf(b.chat))
	if err != nil {
		t.Fatal(err)
	}
	// Recreate the active, published preimage before its terminal grant. The
	// original proposal still binds K0 even though the actual hook later issues K1.
	r.Available, r.Origin, r.Credential = false, "", ""
	r.Publication = nil
	r.Operation.Phase = "protecting"
	if err := files.write(r); err != nil {
		t.Fatal(err)
	}
	normalAdmissionHook(t, b, "PostToolUse", "zalki__list_agents", "")
	if _, err := reconcileAdmissionLocked(b.store); err != nil {
		t.Fatal(err)
	}
	_, err = b.send(t, newID(), "interrupted K0 publication cannot grant K1")
	requireAdmissionRefusal(t, err)
}
