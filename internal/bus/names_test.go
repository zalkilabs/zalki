package bus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// nameChat gives a chat an owner name through the plan and the commit.
func nameChat(t *testing.T, store Store, id, name string) {
	t.Helper()
	plan, err := store.PlanName(id, name)
	if err != nil {
		t.Fatalf("plan %q for %s: %v", name, id, err)
	}
	if err := store.CommitName(plan, "terminal"); err != nil {
		t.Fatalf("commit %q for %s: %v", name, id, err)
	}
}

func wantNameRefusal(t *testing.T, err error, code model.ErrorCode, text string) {
	t.Helper()
	if err == nil || model.ErrorCodeOf(err) != code || !strings.Contains(err.Error(), text) {
		t.Fatalf("error = %v (code %q), want code %q containing %q", err, model.ErrorCodeOf(err), code, text)
	}
}

func resolvedID(t *testing.T, store Store, destination string) string {
	t.Helper()
	var id string
	err := store.locked(func() error {
		v, err := store.resolve(destination)
		id = v.ID
		return err
	})
	if err != nil {
		t.Fatalf("resolve %q: %v", destination, err)
	}
	return id
}

func nameResolveError(t *testing.T, store Store, destination string) error {
	t.Helper()
	return store.locked(func() error {
		_, err := store.resolve(destination)
		return err
	})
}

func TestOwnerNameRoutesToTheChatByNameAndByKind(t *testing.T) {
	store := fixtureStore(t)
	codex, _ := register(t, store, "codex")
	register(t, store, "claude")
	nameChat(t, store, codex.ID, "studio-director")
	if got := resolvedID(t, store, "studio-director"); got != codex.ID {
		t.Fatalf("by name = %s, want %s", got, codex.ID)
	}
	if got := resolvedID(t, store, "codex:studio-director"); got != codex.ID {
		t.Fatalf("by kind and name = %s, want %s", got, codex.ID)
	}
	wantNameRefusal(t, nameResolveError(t, store, "claude:studio-director"), model.CodeUnavailable, "no registered session named")
	if got := resolvedID(t, store, codex.ID); got != codex.ID {
		t.Fatalf("exact ID = %s", got)
	}
}

func TestOwnerNameShowsAsTheNameOnlyWhenTheChatHasNone(t *testing.T) {
	store := fixtureStore(t)
	plain, _ := register(t, store, "codex")
	titled, _ := register(t, store, "codex")
	if err := store.hookName(titled.ID, "native title"); err != nil {
		t.Fatal(err)
	}
	nameChat(t, store, plain.ID, "owner-one")
	nameChat(t, store, titled.ID, "owner-two")
	sessions, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]model.Session{}
	for _, v := range sessions {
		seen[v.ID] = v
	}
	if v := seen[plain.ID]; v.Name != "owner-one" || v.NameSource != ownerNameSource {
		t.Fatalf("chat without a name shows %q (%q)", v.Name, v.NameSource)
	}
	if v := seen[titled.ID]; v.Name != "native title" || v.NameSource == ownerNameSource {
		t.Fatalf("chat with a name shows %q (%q)", v.Name, v.NameSource)
	}
	if got := resolvedID(t, store, "owner-two"); got != titled.ID {
		t.Fatalf("the owner name of a titled chat routes to %s, want %s", got, titled.ID)
	}
	if got := resolvedID(t, store, "native title"); got != titled.ID {
		t.Fatalf("the native name still routes to %s, want %s", got, titled.ID)
	}
}

func TestOwnerNameIsOneStrictPrivateRecord(t *testing.T) {
	store := fixtureStore(t)
	v, _ := register(t, store, "codex")
	nameChat(t, store, v.ID, "studio-director")
	entries, err := os.ReadDir(filepath.Join(store.dir, namesDir))
	if err != nil || len(entries) != 1 || len(entries[0].Name()) != 32+len(".json") {
		t.Fatalf("names folder: %v, %v", err, entries)
	}
	file := filepath.Join(store.dir, namesDir, entries[0].Name())
	wantPrivate(t, file, 0o600)
	wantPrivate(t, filepath.Dir(file), 0o700)
	var raw map[string]any
	data, _ := os.ReadFile(file)
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 6 || raw["schema"] != float64(1) || raw["name"] != "studio-director" || raw["proof"] != "terminal" || raw["id"] != v.ID || raw["generation"] != v.Generation || raw["at"] == "" {
		t.Fatalf("record = %s", data)
	}
}

func wantPrivate(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != mode {
		t.Fatalf("%s: %v, %v", path, err, info)
	}
}

func TestOwnerNameRefusesNamesThatLookLikeAddresses(t *testing.T) {
	store := fixtureStore(t)
	v, _ := register(t, store, "codex")
	uuid := strings.TrimPrefix(v.ID, "codex:")
	// A complete address is refused whatever its kind: the plugin address is claimed
	// before names are looked at, and any kind can be added to the registry.
	for _, name := range []string{v.ID, uuid, "codex:studio", "claude:x", "plugin:" + uuid, "unknownkind:" + uuid, "", " padded", "two\nlines", strings.Repeat("x", 513)} {
		if _, err := store.PlanName(v.ID, name); err == nil || model.ErrorCodeOf(err) != model.CodeInvalidInput {
			t.Fatalf("name %q: %v", name, err)
		}
	}
	if _, err := store.PlanName(v.ID, "plain:name"); err != nil {
		t.Fatalf("a colon after a word that is not a client is allowed: %v", err)
	}
}

func TestOwnerNameNeedsAnExistingLiveChat(t *testing.T) {
	store := fixtureStore(t)
	v, _ := register(t, store, "codex")
	_, err := store.PlanName("codex:00000000-0000-4000-8000-000000000001", "x")
	wantNameRefusal(t, err, model.CodeNotFound, "no registered session")
	_, err = store.PlanName("studio", "x")
	wantNameRefusal(t, err, model.CodeInvalidIdentity, "kind:UUID")
	v.Retired, v.State, v.RetiredReason = true, model.StateRetired, "session_end"
	if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
		t.Fatal(err)
	}
	_, err = store.PlanName(v.ID, "x")
	wantNameRefusal(t, err, model.CodeUnavailable, "retired")
}

func TestOwnerNameRefusesAThirdChatWithTheNameAndListsIt(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	if err := store.hookName(a.ID, "studio"); err != nil {
		t.Fatal(err)
	}
	_, err := store.PlanName(b.ID, "studio")
	wantNameRefusal(t, err, model.CodeConflict, a.ID)
	wantNameRefusal(t, err, model.CodeConflict, "is already used by")
}

func TestOwnerNameThatMatchesAnotherChatLaterIsAmbiguous(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	if err := store.hookName(b.ID, "studio"); err != nil {
		t.Fatal(err)
	}
	err := nameResolveError(t, store, "studio")
	wantNameRefusal(t, err, model.CodeConflict, "ambiguous session name")
	wantNameRefusal(t, err, model.CodeConflict, a.ID)
	wantNameRefusal(t, err, model.CodeConflict, b.ID)
	if got := resolvedID(t, store, a.ID); got != a.ID {
		t.Fatalf("exact ID still works: %s", got)
	}
}

func TestOwnerNameAndNativeNameOfOneChatCountOnce(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	if err := store.hookName(a.ID, "studio"); err != nil {
		t.Fatal(err)
	}
	if got := resolvedID(t, store, "studio"); got != a.ID {
		t.Fatalf("resolved %s, want %s", got, a.ID)
	}
	if _, err := store.PlanName(a.ID, "studio"); err != nil {
		t.Fatalf("the same name again: %v", err)
	}
}

func TestOwnerNameRulesForOneChatAndOneName(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "one")
	plan, err := store.PlanName(a.ID, "one")
	if err != nil || !plan.Done {
		t.Fatalf("the same pair again: done=%v err=%v", plan.Done, err)
	}
	if err := store.CommitName(plan, "terminal"); err != nil {
		t.Fatalf("commit of a plan that is done: %v", err)
	}
	_, err = store.PlanName(a.ID, "two")
	wantNameRefusal(t, err, model.CodeConflict, `already has the name "one"`)
	_, err = store.PlanName(b.ID, "one")
	wantNameRefusal(t, err, model.CodeConflict, `"one" already belongs to `+a.ID)
	if got := resolvedID(t, store, "one"); got != a.ID {
		t.Fatalf("the first owner keeps the name: %s", got)
	}
}

func TestOwnerNameOfARetiredOrMissingChatStaysReservedUntilItIsRemoved(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	a.Retired, a.State, a.RetiredReason = true, model.StateRetired, "session_end"
	if err := store.locked(func() error { return store.saveSession(a) }); err != nil {
		t.Fatal(err)
	}
	if err := nameResolveError(t, store, "studio"); err == nil {
		t.Fatal("a retired chat takes no messages by its name")
	}
	_, err := store.PlanName(b.ID, "studio")
	wantNameRefusal(t, err, model.CodeConflict, `"studio" already belongs to `+a.ID)
	removal, err := store.PlanNameRemoval("studio")
	if err != nil || removal.State != string(model.StateRetired) {
		t.Fatalf("removal plan = %+v, %v", removal, err)
	}
	if err := store.CommitName(removal, "terminal"); err != nil {
		t.Fatal(err)
	}
	nameChat(t, store, b.ID, "studio")
	if got := resolvedID(t, store, "studio"); got != b.ID {
		t.Fatalf("resolved %s, want %s", got, b.ID)
	}
	// The same holds when the chat has no record at all.
	ghost := OwnerName{Schema: recordSchema, Name: "ghost", ID: "codex:00000000-0000-4000-8000-000000000009", Generation: "g", At: model.Timestamp(), Proof: "terminal"}
	encoded, err := json.Marshal(ghost)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownerNameFile(store, "ghost"), append(encoded, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := register(t, store, "codex")
	_, err = store.PlanName(c.ID, "ghost")
	wantNameRefusal(t, err, model.CodeConflict, `"ghost" already belongs to `+ghost.ID)
}

func TestOwnerNameRemovalEndsTheRouteAndKeepsTheChat(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	plan, err := store.PlanNameRemoval("studio")
	if err != nil || !plan.Remove || plan.ID != a.ID || plan.Gone {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if err := store.CommitName(plan, "terminal"); err != nil {
		t.Fatal(err)
	}
	if err := nameResolveError(t, store, "studio"); err == nil {
		t.Fatal("the name still routes")
	}
	if got := resolvedID(t, store, a.ID); got != a.ID {
		t.Fatalf("the chat is gone: %s", got)
	}
	_, err = store.PlanNameRemoval("studio")
	wantNameRefusal(t, err, model.CodeNotFound, `no owner name "studio"`)
	entries, _ := os.ReadDir(filepath.Join(store.dir, namesDir))
	if len(entries) != 0 {
		t.Fatalf("files left: %d", len(entries))
	}
}

func TestOwnerNameCommitRefusesAPlanThatChanged(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	plan, err := store.PlanName(a.ID, "studio")
	if err != nil {
		t.Fatal(err)
	}
	nameChat(t, store, b.ID, "studio")
	err = store.CommitName(plan, "terminal")
	if err == nil {
		t.Fatal("a plan for a name that someone else took was done")
	}
	if got := resolvedID(t, store, "studio"); got != b.ID {
		t.Fatalf("resolved %s, want %s", got, b.ID)
	}
	removal, err := store.PlanNameRemoval("studio")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitName(removal, "terminal"); err != nil {
		t.Fatal(err)
	}
	err = store.CommitName(removal, "terminal")
	wantNameRefusal(t, err, model.CodeNotFound, "no owner name")
}

func TestOwnerNameCommitRefusesAChatThatRestarted(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	plan, err := store.PlanName(a.ID, "studio")
	if err != nil {
		t.Fatal(err)
	}
	a.Generation = newID()
	if err := store.locked(func() error { return store.saveSession(a) }); err != nil {
		t.Fatal(err)
	}
	wantNameRefusal(t, store.CommitName(plan, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
	if _, err := os.Stat(filepath.Join(store.dir, namesDir)); err == nil {
		entries, _ := os.ReadDir(filepath.Join(store.dir, namesDir))
		if len(entries) != 0 {
			t.Fatalf("a record was written: %d files", len(entries))
		}
	}
}

// The commit compares everything the owner was shown, not only the chat and its generation.
func TestOwnerNameCommitRefusesAnyChangeOfWhatWasShown(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	for name, change := range map[string]func(*model.Session){
		"folder":     func(v *model.Session) { v.CWD = filepath.Join(v.CWD, "elsewhere") },
		"shown name": func(v *model.Session) { v.Name = "native" },
	} {
		plan, err := store.PlanName(a.ID, "studio")
		if err != nil {
			t.Fatal(err)
		}
		changed := a
		change(&changed)
		if err := store.locked(func() error { return store.saveSession(changed) }); err != nil {
			t.Fatal(err)
		}
		wantNameRefusal(t, store.CommitName(plan, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
		if err := store.locked(func() error { return store.saveSession(a) }); err != nil {
			t.Fatal(err)
		}
		if names, _, err := store.OwnerNames(); err != nil || len(names) != 0 {
			t.Fatalf("%s: a record was written: %+v, %v", name, names, err)
		}
	}
}

// A removal is done only for the record that was shown.
func TestOwnerNameRemovalCommitRefusesAnotherRecordOfTheSameName(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	removal, err := store.PlanNameRemoval("studio")
	if err != nil {
		t.Fatal(err)
	}
	again, err := store.PlanNameRemoval("studio")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitName(again, "terminal"); err != nil {
		t.Fatal(err)
	}
	plan, err := store.PlanName(a.ID, "studio")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitName(plan, "other way"); err != nil {
		t.Fatal(err)
	}
	wantNameRefusal(t, store.CommitName(removal, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
	if got := resolvedID(t, store, "studio"); got != a.ID {
		t.Fatalf("the new record was removed: %s", got)
	}
}

// A names folder that is a link, or that others can read, is not trusted for
// listing, lookup, planning or removal.
func TestOwnerNamesFolderThatIsALinkOrNotPrivateIsRefused(t *testing.T) {
	checkNamesFolderIsRefused(t, "linked folder", linkNamesFolder)
	checkNamesFolderIsRefused(t, "open folder", openNamesFolder)
}

func linkNamesFolder(t *testing.T, dir string) {
	t.Helper()
	moved := dir + "-moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
}

func openNamesFolder(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

func checkNamesFolderIsRefused(t *testing.T, name string, damage func(t *testing.T, dir string)) {
	t.Helper()
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	removal, err := store.PlanNameRemoval("studio")
	if err != nil {
		t.Fatal(err)
	}
	damage(t, filepath.Join(store.dir, namesDir))
	if _, _, err := store.OwnerNames(); err == nil {
		t.Fatalf("%s: the list was read", name)
	}
	if _, err := store.PlanNameRemoval("studio"); err == nil {
		t.Fatalf("%s: a removal plan was made", name)
	}
	if _, err := store.PlanName(b.ID, "other"); err == nil {
		t.Fatalf("%s: a name plan was made", name)
	}
	if err := store.CommitName(removal, "terminal"); err == nil {
		t.Fatalf("%s: a removal was done", name)
	}
	if err := nameResolveError(t, store, "studio"); err == nil {
		t.Fatalf("%s: the name still routes", name)
	}
	if _, err := os.Stat(ownerNameFile(store, "studio")); err != nil {
		t.Fatalf("%s: the record was touched: %v", name, err)
	}
}

// A file for the exact name that cannot be read is left as it is; damaged files of
// other names do not block a new name.
func TestOwnerNameIsNotWrittenOverARecordThatCannotBeRead(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "other")
	b, _ := register(t, store, "codex")
	for label, content := range map[string]string{
		"unsupported schema": `{"schema":2,"name":"studio","id":"` + b.ID + `","generation":"g","at":"x","proof":"terminal"}`,
		"damaged":            "not json",
	} {
		path := ownerNameFile(store, "studio")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := store.PlanName(b.ID, "studio")
		wantNameRefusal(t, err, model.CodeConflict, "cannot be read; it is left as it is")
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Fatalf("%s: the file changed: %q, %v", label, got, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	// An unreadable file for another name does not block this one.
	if err := os.WriteFile(ownerNameFile(store, "broken"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	nameChat(t, store, b.ID, "studio")
}

// The removal commit also compares the chat's generation and whether it retired.
func TestOwnerNameRemovalCommitRefusesAChatThatRestartedOrRetired(t *testing.T) {
	for label, change := range map[string]func(*model.Session){
		"restarted": func(v *model.Session) { v.Generation = newID() },
		"retired":   func(v *model.Session) { v.Retired, v.State, v.RetiredReason = true, model.StateRetired, "session_end" },
	} {
		store := fixtureStore(t)
		a, _ := register(t, store, "codex")
		nameChat(t, store, a.ID, "studio")
		removal, err := store.PlanNameRemoval("studio")
		if err != nil {
			t.Fatal(err)
		}
		changed := a
		change(&changed)
		if err := store.locked(func() error { return store.saveSession(changed) }); err != nil {
			t.Fatal(err)
		}
		wantNameRefusal(t, store.CommitName(removal, "terminal"), model.CodeConflict, "Something changed. Nothing was done.")
		if _, err := os.Stat(ownerNameFile(store, "studio")); err != nil {
			t.Fatalf("%s: the record was removed: %v", label, err)
		}
	}
}

func TestTwoCommandsGivingOneNameLeaveExactlyOneWinner(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	b, _ := register(t, store, "codex")
	planA, err := store.PlanName(a.ID, "studio")
	if err != nil {
		t.Fatal(err)
	}
	planB, err := store.PlanName(b.ID, "studio")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, plan := range []NamePlan{planA, planB} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = store.CommitName(plan, "terminal")
		}()
	}
	wg.Wait()
	if (results[0] == nil) == (results[1] == nil) {
		t.Fatalf("results = %v, want exactly one success", results)
	}
	names, _, err := store.OwnerNames()
	if err != nil || len(names) != 1 {
		t.Fatalf("names = %+v, %v", names, err)
	}
}

func TestOwnerNameFilesThatAreNotValidAreSkippedAndCounted(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "good")
	dir := filepath.Join(store.dir, namesDir)
	good, err := os.ReadFile(ownerNameFile(store, "good"))
	if err != nil {
		t.Fatal(err)
	}
	write := func(file string, content []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	record := func(mutate func(map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		mutate(m)
		out, _ := json.Marshal(m)
		return out
	}
	other := func(name string) string { return filepath.Base(ownerNameFile(store, name)) }
	write(other("unknown"), record(func(m map[string]any) { m["name"] = "unknown"; m["extra"] = 1 }))
	write(other("schema"), record(func(m map[string]any) { m["name"] = "schema"; m["schema"] = 2 }))
	write(other("address"), record(func(m map[string]any) { m["name"] = "address"; m["id"] = "not-an-address" }))
	write(other("wrongfile"), record(func(m map[string]any) { m["name"] = "someone else" }))
	write(other("garbage"), []byte("not json"))
	write(other("big"), record(func(m map[string]any) { m["name"] = "big"; m["proof"] = strings.Repeat("x", 5000) }))
	if err := os.Symlink(ownerNameFile(store, "good"), filepath.Join(dir, other("link"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, other("folder")), 0o700); err != nil {
		t.Fatal(err)
	}
	write("note.txt", []byte("ignored"))
	names, skipped, err := store.OwnerNames()
	if err != nil || len(names) != 1 || names[0].Name != "good" || skipped != 8 {
		t.Fatalf("names = %+v, skipped = %d, err = %v", names, skipped, err)
	}
	if got := resolvedID(t, store, "good"); got != a.ID {
		t.Fatalf("a bad neighbour broke routing: %s", got)
	}
	if err := nameResolveError(t, store, "link"); err == nil {
		t.Fatal("a symbolic link routed")
	}
}

func TestOwnerNamesSurvivePruneOfRetiredChats(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	nameChat(t, store, a.ID, "studio")
	a.Retired, a.State, a.RetiredReason = true, model.StateRetired, "session_end"
	if err := store.locked(func() error { return store.saveSession(a) }); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PruneIdle(false, nil, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ownerNameFile(store, "studio")); err != nil {
		t.Fatalf("prune removed the name: %v", err)
	}
	names, _, err := store.OwnerNames()
	if err != nil || len(names) != 1 {
		t.Fatalf("names = %+v, %v", names, err)
	}
}

func TestNoNamesFolderMeansNoNamesAndNoChange(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	if err := store.hookName(a.ID, "native"); err != nil {
		t.Fatal(err)
	}
	names, skipped, err := store.OwnerNames()
	if err != nil || len(names) != 0 || skipped != 0 {
		t.Fatalf("names = %+v, %d, %v", names, skipped, err)
	}
	if got := resolvedID(t, store, "native"); got != a.ID {
		t.Fatalf("resolved %s", got)
	}
	if _, err := os.Stat(filepath.Join(store.dir, namesDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reading made the names folder: %v", err)
	}
}

func TestOwnerNameIsInTheStateFolders(t *testing.T) {
	for _, folder := range stateFolders {
		if folder == namesDir {
			return
		}
	}
	t.Fatal("the doctor does not check the names folder")
}

func TestSendByOwnerNameReachesTheChatAndTheSenderShowsItsOwnerName(t *testing.T) {
	service := newTestService(t)
	store := service.Store
	from, fromKey, to, _ := registerPair(t, store, "claude", "codex")
	nameChat(t, store, to.ID, "studio-director")
	nameChat(t, store, from.ID, "the-manager")
	msg, err := service.Send(t.Context(), SendRequest{Actor: from.ID, Capability: fromKey, To: "studio-director", MessageID: newID(), Body: "ping"})
	if err != nil || msg.To != to.ID {
		t.Fatalf("message = %+v, err = %v", msg, err)
	}
	if msg.FromName != "the-manager" {
		t.Fatalf("the receiver sees the sender as %q", msg.FromName)
	}
	_, err = service.Send(t.Context(), SendRequest{Actor: from.ID, Capability: fromKey, To: "nobody", MessageID: newID(), Body: "ping"})
	wantNameRefusal(t, err, model.CodeUnavailable, "no registered session named")
}

func TestOwnerNameThatTheChatAlreadyHasNatively(t *testing.T) {
	store := fixtureStore(t)
	a, _ := register(t, store, "codex")
	if err := store.hookName(a.ID, "studio"); err != nil {
		t.Fatal(err)
	}
	_, err := store.PlanName(a.ID, "studio")
	wantNameRefusal(t, err, model.CodeConflict, `"studio" is already the name of this chat`)
}
