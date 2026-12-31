package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// aliasStore is an empty state with its own client folders; it returns the home and the store.
func aliasStore(t *testing.T) (home, state string, store bus.Store) {
	t.Helper()
	for _, key := range []string{"CODEX_HOME", "CURSOR_CONFIG_DIR", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	home = t.TempDir()
	state = filepath.Join(home, "state")
	return home, state, bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
}

// registerChats registers one chat for each native ID.
func registerChats(t *testing.T, store bus.Store, natives ...string) []model.Session {
	t.Helper()
	chats := make([]model.Session, 0, len(natives))
	for _, native := range natives {
		chat, _, err := store.Register("cursor", "00000000-0000-4000-8000-0000000000"+native, "/fixture", nil)
		if err != nil {
			t.Fatal(err)
		}
		chats = append(chats, chat)
	}
	return chats
}

func giveName(t *testing.T, store bus.Store, id, name string) {
	t.Helper()
	plan, err := store.PlanName(id, name)
	if err == nil {
		err = store.CommitName(plan, "terminal")
	}
	if err != nil {
		t.Fatal(err)
	}
}

func replaceChat(t *testing.T, store bus.Store, old, next, name string) {
	t.Helper()
	plan, err := store.PlanReplace(old, next, name)
	if err == nil {
		err = store.CommitReplace(plan, "terminal")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// checkListRow checks one row of list --json against what the store listed: the
// name, the aliases (an array, never null) and that every other key is as it was.
func checkListRow(t *testing.T, row map[string]json.RawMessage, stored model.Session, wantName string, wantAliases []string) {
	t.Helper()
	var name string
	if raw, ok := row["name"]; ok {
		if err := json.Unmarshal(raw, &name); err != nil {
			t.Fatal(err)
		}
	}
	var aliases []string
	if err := json.Unmarshal(row["aliases"], &aliases); err != nil || aliases == nil || !reflect.DeepEqual(aliases, wantAliases) || name != wantName {
		t.Errorf("%s: name %q aliases %s, want %q %q", stored.ID, name, row["aliases"], wantName, wantAliases)
	}
	delete(row, "aliases")
	before, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var oldRow map[string]json.RawMessage
	if err := json.Unmarshal(before, &oldRow); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(row, oldRow) {
		t.Errorf("%s: the other keys changed: %v, was %v", stored.ID, row, oldRow)
	}
}

func TestListJSONHasTheOtherNamesOfEachChatAndNothingElseChanges(t *testing.T) {
	home, state, store := aliasStore(t)
	chats := registerChats(t, store, "71", "72", "73", "74")
	named, old, other, bare := chats[0], chats[1], chats[2], chats[3]
	giveName(t, store, named.ID, "studio")
	giveName(t, store, old.ID, "web-app")
	giveName(t, store, other.ID, "aardvark")
	replaceChat(t, store, old.ID, other.ID, "")

	output, _, err := execute(t, home, "", "list", "--json", "--state", state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, `"aliases": null`) || strings.Contains(output, `"aliases":null`) {
		t.Fatalf("aliases must be [] and never null: %s", output)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(output), &rows); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListWithAliases()
	if err != nil || len(rows) != len(list.Sessions) || len(rows) != 3 {
		t.Fatalf("rows %d, stored %d, err %v", len(rows), len(list.Sessions), err)
	}
	want := map[string]struct {
		name    string
		aliases []string
	}{named.ID: {"studio", []string{}}, other.ID: {"aardvark", []string{"web-app"}}, bare.ID: {"", []string{}}}
	for i, row := range rows {
		w := want[list.Sessions[i].ID]
		checkListRow(t, row, list.Sessions[i], w.name, w.aliases)
	}
}

func TestListRowsAlwaysHaveAnAliasesArray(t *testing.T) {
	rows := listRows([]model.Session{{ID: "cursor:one"}, {ID: "cursor:two"}}, map[string][]string{"cursor:two": {"a", "b"}})
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(raw); !strings.Contains(text, `"aliases":[]`) || !strings.Contains(text, `"aliases":["a","b"]`) || strings.Contains(text, "null") {
		t.Fatalf("rows: %s", text)
	}
	if got := listRows(nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("no sessions must give an empty list, got %#v", got)
	}
}

// listNamesFixture is a state with three chats, one owner name and one replacement,
// so that the names and replacements folders exist.
func listNamesFixture(t *testing.T) (home, state string) {
	t.Helper()
	home, state, store := aliasStore(t)
	chats := registerChats(t, store, "81", "82", "83")
	giveName(t, store, chats[0].ID, "studio")
	replaceChat(t, store, chats[1].ID, chats[2].ID, "desk")
	return home, state
}

// wantQuietList runs list and wants status 0, no note and the output in want (when it is not empty).
func wantQuietList(t *testing.T, label, home, want string, args ...string) string {
	t.Helper()
	out, note, err := execute(t, home, "", args...)
	if err != nil || note != "" || (want != "" && out != want) {
		t.Fatalf("%s: %v %q %q", label, err, note, out)
	}
	return out
}

// checkDamagedFolder damages one folder of records and checks the list: with
// --complete it ends as it does for a skipped session, without it nothing changes.
func checkDamagedFolder(t *testing.T, folder string) {
	t.Helper()
	home, state := listNamesFixture(t)
	plain := wantQuietList(t, folder+": before the damage", home, "", "list", "--json", "--state", state)
	wantQuietList(t, folder+": a whole list with --complete", home, plain, "list", "--json", "--complete", "--state", state)
	if err := os.WriteFile(filepath.Join(state, folder, "damaged.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, note, err := execute(t, home, "", "list", "--json", "--complete", "--state", state)
	if err != errListIncomplete || commandExitCode(err) != exitListIncomplete { //nolint:errorlint // The exit status is chosen by identity.
		t.Fatalf("%s: error %v, exit %d", folder, err, commandExitCode(err))
	}
	if out != plain || !strings.Contains(note, "1 name or replacement record cannot be read, so some aliases may be missing.") {
		t.Fatalf("%s: output changed or no note: %q %q", folder, out, note)
	}
	if _, _, err := execute(t, home, "", "list", "--complete", "--state", state); err != errListIncomplete { //nolint:errorlint // Identity on purpose.
		t.Fatalf("%s: text list: %v", folder, err)
	}
	wantQuietList(t, folder+": without --complete", home, plain, "list", "--json", "--state", state)
}

// A record of a name or of a replacement that cannot be read could hold a name of a
// chat. With --complete the list then ends as it does for a skipped session (status 3,
// everything printed); without the flag nothing changes.
func TestListCompleteFailsWhenANameOrReplacementRecordCannotBeRead(t *testing.T) {
	for _, folder := range []string{"names", "replacements"} {
		checkDamagedFolder(t, folder)
	}
}

func TestUnreadNamesNoteIsOnlyForComplete(t *testing.T) {
	var errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&errOut)
	if unreadNamesNote(cmd, 2, false) != 0 || unreadNamesNote(cmd, 0, true) != 0 || errOut.Len() != 0 {
		t.Fatalf("no note and no count without the flag or without a record: %q", errOut.String())
	}
	if unreadNamesNote(cmd, 2, true) != 2 || !strings.Contains(errOut.String(), "2 name or replacement records cannot be read") {
		t.Fatalf("note: %q", errOut.String())
	}
}
