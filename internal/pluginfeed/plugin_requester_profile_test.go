package pluginfeed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
	"github.com/zalkilabs/zalki/internal/statefile"
)

func newRequesterProfileFixture(t *testing.T) inboxReadFixture {
	t.Helper()
	x := newInboxReadFixture(t, `{"native_config_dir":"/forged","from":"forged"}`)
	if err := x.f.GrantPluginAccess(PluginAccess{Status: true, Receive: true, RequesterProfile: true}); err != nil {
		t.Fatal(err)
	}
	var err error
	x.status, err = x.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	x.from.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
	x.from.NativeConfigDir = t.TempDir()
	path, _ := sessionTestPath(x.f.store, x.from.ID)
	if err := writeJSON(path, x.from); err != nil {
		t.Fatal(err)
	}
	request := x.request()
	request.Body = x.message.Body
	x.message, err = x.service.Send(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestRequesterProfileRequiresBoundOptIn(t *testing.T) {
	for _, kind := range []string{"no-opt-in", "nil", "foreign-installation", "foreign-pin", "checked-revision", "revoke", "regrant", "scope", "changed-executable"} {
		t.Run(kind, func(t *testing.T) {
			checkRequesterProfileOptIn(t, kind)
		})
	}
}

func checkRequesterProfileOptIn(t *testing.T, kind string) {
	t.Helper()
	x := newRequesterProfileFixture(t)
	before := x.status
	before = alterRequesterProfileOptIn(t, x, before, kind)
	launch := &before
	if kind == "nil" {
		launch = nil
	}
	got, code := x.f.ReadRequesterProfileBound(t.Context(), launch, x.message.ID)
	if got != nil || code == "ok" {
		t.Fatal("UNAUTHORIZED_PROFILE", got, code)
	}
}

func TestRequesterProfileBindsUnconsumedInbox(t *testing.T) {
	x := newRequesterProfileFixture(t)
	for range 2 {
		got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, x.message.ID)
		if code != "ok" || got == nil || got.ID != x.from.ID || got.Generation != x.from.Generation || got.NativeConfigDir != x.from.NativeConfigDir || got.Owner == nil || *got.Owner != *x.from.Owner {
			t.Fatal("AUTHENTICATED_REQUESTER_LOST", got, code)
		}
	}
	for _, id := range []string{model.NewUUID(), "../private", "", strings.ToUpper("abcdef00-0000-4000-8000-000000000001")} {
		if got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, id); got != nil || code == "ok" {
			t.Fatal("FOREIGN_MESSAGE_PROFILE", got, code)
		}
	}
	if code := x.f.ConsumePluginInbox(&x.status, x.message.ID); code != "ok" {
		t.Fatal("CONSUME_FAILED", code)
	}
	if got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, x.message.ID); got != nil || code != "denied" {
		t.Fatal("CONSUMED_PROFILE_REUSED", got, code)
	}
}

func TestRequesterProfileRefusesChangedEvidence(t *testing.T) {
	for _, kind := range []string{"generation", "orphan", "foreign", "receipt", "size", "retired", "profile", "owner", "ack-before-index", "index", "plugin-record"} {
		t.Run(kind, func(t *testing.T) {
			checkRequesterProfileEvidence(t, kind)
		})
	}
}

func checkRequesterProfileEvidence(t *testing.T, kind string) {
	t.Helper()
	x := newRequesterProfileFixture(t)
	path, _ := sessionTestPath(x.f.store, x.from.ID)
	switch kind {
	case "generation":
		x.from.Generation = model.NewUUID()
	case "retired":
		x.from.Retired = true
	case "profile":
		x.from.NativeConfigDir = ""
	case "owner":
		x.from.Owner = nil
	}
	if err := writeJSON(path, x.from); err != nil {
		t.Fatal(err)
	}
	alterRequesterProfileEvidence(t, x, kind)
	got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, x.message.ID)
	if got != nil || code == "ok" {
		t.Fatal("CHANGED_REQUESTER_RELEASED", got, code)
	}
	if (kind == "index" || kind == "plugin-record") && code != "unavailable" {
		t.Fatal("INTERNAL_PROFILE_ERROR_NOT_MAPPED", got, code)
	}
	if kind == "generation" && code != "stale_requester" {
		t.Fatal("GENERATION_NOT_CHECKED", code)
	}
}

func TestRequesterProfileRefreshesWithoutActivity(t *testing.T) {
	x := newRequesterProfileFixture(t)
	before := journalSnapshot(t, x.f.store)
	if got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, x.message.ID); got == nil || code != "ok" {
		t.Fatal(code)
	}
	if !reflect.DeepEqual(before, journalSnapshot(t, x.f.store)) {
		t.Fatal("PROFILE_CHANGED_STATE")
	}
	x.from.NativeConfigDir = t.TempDir()
	path, _ := sessionTestPath(x.f.store, x.from.ID)
	if err := writeJSON(path, x.from); err != nil {
		t.Fatal(err)
	}
	got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, x.message.ID)
	if code != "ok" || got.NativeConfigDir != x.from.NativeConfigDir {
		t.Fatal("CACHED_PROFILE", got, code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, code := x.f.ReadRequesterProfileBound(ctx, &x.status, x.message.ID); got != nil || code != "unavailable" {
		t.Fatal("CANCELED_PROFILE_RELEASED", got, code)
	}
}

func TestRequesterProfileGrantCompatibility(t *testing.T) {
	x := newInboxReadFixture(t, "")
	p, raw, err := x.f.loadPlugin()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("requester_profile")) {
		t.Fatal("LEGACY_BYTES_CHANGED")
	}
	reencoded, err := statefile.EncodeJSON(p, 16<<10)
	if err != nil || !bytes.Equal(raw, reencoded) {
		t.Fatal("LEGACY_REENCODING_CHANGED", err)
	}
	// Independent legacy revision recipe, fixed before the new access existed.
	pin := p.Launch.PinSHA256
	legacy := "zalki-plugin-revision/1\ninstallation " + p.ID + "\npin " + pin + "\nscope " + `"all"` + "\nstatus true\nreceive true\nsend \nread \nsettings {}\n"
	sum := sha256.Sum256([]byte(legacy))
	if p.Revision != hex.EncodeToString(sum[:]) {
		t.Fatal("LEGACY_REVISION_CHANGED")
	}
	before := journalSnapshot(t, x.f.store)
	if _, _, err := x.f.loadPlugin(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, journalSnapshot(t, x.f.store)) {
		t.Fatal("LEGACY_LOAD_REWROTE")
	}
	p.Access.RequesterProfile = true
	if pluginRevision(p) == x.status.Revision {
		t.Fatal("PROFILE_NOT_IN_REVISION")
	}
	if err := x.f.checkAccess(PluginAccess{RequesterProfile: true}); err == nil {
		t.Fatal("PROFILE_WITHOUT_RECEIVE")
	}
	checkRequesterProfileGrantEncoding(t, p, raw)
	checkRequesterProfileGrantUpdate(t, p)
}

func TestRequesterProfileRequiresCurrentAdmissionRevision(t *testing.T) {
	checkRequesterProfilePriorAdmission(t)
	fresh, before, current := checkRequesterProfileIdenticalGrant(t)
	checkRequesterProfileRestoredGrant(t, fresh, before, current)
	checkRequesterProfileDifferentGrant(t, fresh, before)
}

func alterRequesterProfileEvidence(t *testing.T, x inboxReadFixture, kind string) {
	t.Helper()
	messagePath := x.f.store.Dir() + "/messages/" + x.message.ID + ".json"
	switch kind {
	case "orphan":
		if err := os.Remove(messagePath); err != nil {
			t.Fatal(err)
		}
	case "foreign":
		m := x.message
		m.To = "plugin:" + model.NewUUID()
		if err := saveTestMessage(x.f.store, m); err != nil {
			t.Fatal(err)
		}
	case "receipt":
		m := x.message
		m.Receipt = nil
		if err := saveTestMessage(x.f.store, m); err != nil {
			t.Fatal(err)
		}
	case "ack-before-index":
		m := x.message
		m.AcknowledgedAt = m.CreatedAt
		if err := saveTestMessage(x.f.store, m); err != nil {
			t.Fatal(err)
		}
	case "size":
		alterRequesterProfileIndexSize(t, x)
	case "plugin-record":
		if err := os.WriteFile(x.f.pluginPath(), []byte(`null`), 0600); err != nil {
			t.Fatal(err)
		}
	case "index":
		if err := os.WriteFile(x.f.inboxIndexPath(), []byte(`null`), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func checkRequesterProfileGrantEncoding(t *testing.T, p pluginRecord, raw []byte) {
	t.Helper()
	for _, value := range []string{`"requester_profile":null,`, `"Requester_Profile":true,`, `"requester_profile":true,"requester_profile":false,`, `"unknown":true,`} {
		bad := bytes.Replace(raw, []byte(`"access": {`), []byte(`"access": {`+value), 1)
		var out pluginRecord
		if decodePluginRecord(bad, &out) == nil {
			t.Fatal("AMBIGUOUS_ACCESS_ACCEPTED", value)
		}
	}
	encoded, err := statefile.EncodeJSON(p, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the previous access type with its strict outer reader.
	var old struct {
		Access struct {
			Status, Receive bool
			Send, Read      []string
		}
	}
	var only map[string]json.RawMessage
	if json.Unmarshal(encoded, &only) != nil {
		t.Fatal("bad encoded record")
	}
	oldRaw, _ := json.Marshal(map[string]any{"Access": only["access"]})
	if statefile.DecodeStrictRecordJSON(oldRaw, &old) == nil {
		t.Fatal("OLD_READER_ADOPTED_NEW_GRANT")
	}
}

func checkRequesterProfileGrantUpdate(t *testing.T, p pluginRecord) {
	t.Helper()
	declaration := json.RawMessage(`{"status":true,"receive":true,"send":false,"read":false}`)
	if commitAccessError(p.Access, declaration, true) == nil {
		t.Fatal("INSTALL_GRANTED_PROFILE")
	}
	p.Install = &PluginInstallReceipt{Access: declaration}
	if checkUpdateReview(p, PluginAccess{Status: true, Receive: true}, declaration, false) == nil {
		t.Fatal("UNREVIEWED_UPDATE_DROPPED_PROFILE")
	}
	if err := checkUpdateReview(p, PluginAccess{Status: true, Receive: true}, declaration, true); err != nil {
		t.Fatal("REVIEWED_UPDATE_REFUSED", err)
	}
	if checkUpdateReview(p, p.Access, declaration, true) == nil {
		t.Fatal("UPDATE_RETAINED_PROFILE")
	}
}

func checkRequesterProfilePriorAdmission(t *testing.T) {
	t.Helper()
	x := newInboxReadFixture(t, "")
	old := x.message
	if err := x.f.GrantPluginAccess(PluginAccess{Receive: true, RequesterProfile: true}); err != nil {
		t.Fatal(err)
	}
	status, err := x.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	if got, code := x.f.ReadRequesterProfileBound(t.Context(), &status, old.ID); got != nil || code != "denied" {
		t.Fatal("OLD_ADMISSION_NEW_DISCLOSURE", got, code)
	}
	ordinary, code := x.f.NextPluginInbox(&status)
	if code != "ok" || ordinary == nil || ordinary.ID != old.ID {
		t.Fatal("PRIOR_REVISION_INBOX_BEHAVIOR_CHANGED", ordinary, code)
	}
}

func checkRequesterProfileIdenticalGrant(t *testing.T) (inboxReadFixture, PluginFeedStatus, PluginFeedStatus) {
	t.Helper()
	fresh := newRequesterProfileFixture(t)
	before := fresh.status
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &before, fresh.message.ID); got == nil || code != "ok" {
		t.Fatal("FRESH_ADMISSION_CONTROL", code)
	}
	if err := fresh.f.GrantPluginAccess(before.Access); err != nil {
		t.Fatal(err)
	}
	current, err := fresh.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	// An identical grant keeps the same revision; changing owner access does not.
	if current.Revision != before.Revision {
		t.Fatal("IDENTICAL_GRANT_REVISION_CHANGED")
	}
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &current, fresh.message.ID); got == nil || code != "ok" {
		t.Fatal("IDENTICAL_POLICY_BECAME_INELIGIBLE", got, code)
	}
	return fresh, before, current
}

func checkRequesterProfileRestoredGrant(t *testing.T, fresh inboxReadFixture, before, current PluginFeedStatus) {
	t.Helper()
	if err := fresh.f.RevokePluginAccess(); err != nil {
		t.Fatal(err)
	}
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &current, fresh.message.ID); got != nil || code != "revoked" {
		t.Fatal("REVOKED_POLICY_DISCLOSED_PROFILE", got, code)
	}
	if err := fresh.f.GrantPluginAccess(before.Access); err != nil {
		t.Fatal(err)
	}
	if err := fresh.f.EnablePluginFeed(true); err != nil {
		t.Fatal(err)
	}
	restored, err := fresh.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	if restored.Epoch == before.Epoch || restored.Revision != before.Revision {
		t.Fatal("RESTORED_POLICY_FIXTURE")
	}
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &restored, fresh.message.ID); got == nil || code != "ok" {
		t.Fatal("RESTORED_POLICY_REFUSED_MATCHING_ADMISSION", got, code)
	}
}

func checkRequesterProfileDifferentGrant(t *testing.T, fresh inboxReadFixture, before PluginFeedStatus) {
	t.Helper()
	if err := fresh.f.GrantPluginAccess(PluginAccess{Status: false, Receive: true, RequesterProfile: true}); err != nil {
		t.Fatal(err)
	}
	current, err := fresh.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &current, fresh.message.ID); got != nil || code != "denied" {
		t.Fatal("DIFFERENT_POLICY_USED_PRIOR_ADMISSION", got, code)
	}
	if err := fresh.f.GrantPluginAccess(before.Access); err != nil {
		t.Fatal(err)
	}
	current, err = fresh.f.PluginStatus()
	if err != nil {
		t.Fatal(err)
	}
	if got, code := fresh.f.ReadRequesterProfileBound(t.Context(), &current, fresh.message.ID); got == nil || code != "ok" {
		t.Fatal("RETURNED_POLICY_REFUSED_MATCHING_ADMISSION", got, code)
	}
}

func alterRequesterProfileOptIn(t *testing.T, x inboxReadFixture, before PluginFeedStatus, kind string) PluginFeedStatus {
	t.Helper()
	switch kind {
	case "no-opt-in":
		before.Access.RequesterProfile = false
	case "foreign-installation":
		before.ID = model.NewUUID()
	case "foreign-pin":
		pin := *before.Launch
		pin.PinSHA256 = strings.Repeat("a", 64)
		before.Launch = &pin
	case "checked-revision":
		before.Revision = strings.Repeat("a", 64)
	case "revoke":
		if err := x.f.RevokePluginAccess(); err != nil {
			t.Fatal(err)
		}
	case "regrant":
		if err := x.f.GrantPluginAccess(PluginAccess{Receive: true, RequesterProfile: true}); err != nil {
			t.Fatal(err)
		}
	case "scope":
		if err := x.f.ConfigurePluginScope("none"); err != nil {
			t.Fatal(err)
		}
	case "changed-executable":
		if err := os.WriteFile(before.Launch.Executable, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return before
}

func alterRequesterProfileIndexSize(t *testing.T, x inboxReadFixture) {
	t.Helper()
	index := x.index(t)
	found := false
	for i := range index.Entries {
		if index.Entries[i].ID == x.message.ID {
			index.Entries[i].Bytes++
			found = true
		}
	}
	if !found {
		t.Fatal("size fixture target absent")
	}
	x.putIndex(t, index)
}
