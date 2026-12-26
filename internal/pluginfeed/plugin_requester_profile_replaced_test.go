package pluginfeed

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

// replacementChat registers a chat with a valid profile and an owner.
func replacementChat(t *testing.T, x inboxReadFixture) (model.Session, string) {
	t.Helper()
	next, key := register(t, x.f.store, "cursor")
	process, err := procwatch.Read(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	next.Owner = &model.ProcessRef{PID: os.Getpid(), Start: process.Start, Role: "client"}
	next.NativeConfigDir = t.TempDir()
	path, _ := sessionTestPath(x.f.store, next.ID)
	if err := writeJSON(path, next); err != nil {
		t.Fatal(err)
	}
	return next, key
}

func wantBoundProfile(t *testing.T, x inboxReadFixture, row model.Session, message string) {
	t.Helper()
	got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, message)
	if code != "ok" || got == nil || got.ID != row.ID || got.Generation != row.Generation || got.NativeConfigDir != row.NativeConfigDir || got.Owner == nil || *got.Owner != *row.Owner {
		t.Fatal("PROFILE_MISSING", got, code)
	}
}

func wantBoundRefusal(t *testing.T, x inboxReadFixture, message string) {
	t.Helper()
	if got, code := x.f.ReadRequesterProfileBound(t.Context(), &x.status, message); got != nil || code != "unavailable" {
		t.Fatal("REPLACED_CHAT_PROFILE", got, code)
	}
}

// interruptReplacement leaves the state of a crash right after the record of the
// replacement was written: it does the replacement, then puts the file of the old
// chat back as it was before. The record is there, and the old chat is not retired.
func interruptReplacement(t *testing.T, x inboxReadFixture, next model.Session) {
	t.Helper()
	path, _ := sessionTestPath(x.f.store, x.from.ID)
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := x.f.store.PlanReplace(x.from.ID, next.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.f.store.CommitReplace(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.WriteAtomic(path, saved); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(x.f.store.Dir(), "replacements", strings.ReplaceAll(x.from.ID, ":", "_")+".json")
	if _, err := os.Stat(record); err != nil {
		t.Fatal("the record is not there", err)
	}
	raw, err := os.ReadFile(path)
	var row model.Session
	if err != nil || json.Unmarshal(raw, &row) != nil || row.Retired {
		t.Fatal("the old chat is retired", err)
	}
}

func TestRequesterProfileEndsWhenAReplacementIsRecordedButNotFinished(t *testing.T) {
	x := newRequesterProfileFixture(t)
	next, key := replacementChat(t, x)
	wantBoundProfile(t, x, x.from, x.message.ID)

	interruptReplacement(t, x, next)
	cut := journalSnapshot(t, x.f.store)
	wantBoundRefusal(t, x, x.message.ID)
	if !reflect.DeepEqual(cut, journalSnapshot(t, x.f.store)) {
		t.Fatal("the refusal changed the state")
	}

	// The replacement chat has its own request and its own profile.
	request := x.request()
	request.Actor, request.Capability = next.ID, key
	message, err := x.service.Send(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	wantBoundProfile(t, x, next, message.ID)
	wantBoundRefusal(t, x, x.message.ID)

	// Finishing the replacement changes nothing for the old chat.
	plan, err := x.f.store.PlanReplace(x.from.ID, next.ID, "")
	if err != nil || !plan.Done {
		t.Fatal(plan, err)
	}
	if err := x.f.store.CommitReplace(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	wantBoundRefusal(t, x, x.message.ID)
	wantBoundProfile(t, x, next, message.ID)
}

func TestRequesterProfileStaysWhenAnotherPairIsReplaced(t *testing.T) {
	x := newRequesterProfileFixture(t)
	third, _ := replacementChat(t, x)
	fourth, _ := replacementChat(t, x)
	plan, err := x.f.store.PlanReplace(third.ID, fourth.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.f.store.CommitReplace(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	wantBoundProfile(t, x, x.from, x.message.ID)
}
