package bus

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
)

// aliasFixture is a state where chats are reached by native names, by names the
// owner gave, by names of replacements (also through a chain), by a name that
// two chats hold, and by no name at all.
type aliasFixture struct {
	store                      Store
	native, owned, chain, bare model.Session
	twin, dup, zed             model.Session
}

func newAliasFixture(t *testing.T) aliasFixture {
	t.Helper()
	store := fixtureStore(t)
	f := aliasFixture{store: store}
	// A chat with its own name takes two old chats: one the owner named, one with a native name.
	f.native = namedChat(t, store, "codex", "alpha")
	ownerNamed, _ := register(t, store, "codex")
	nameChat(t, store, ownerNamed.ID, "web-a")
	replaceChats(t, store, ownerNamed.ID, f.native.ID, "")
	titled := namedChat(t, store, "codex", "legacy")
	replaceChats(t, store, titled.ID, f.native.ID, "")
	// A chat without a native name shows the first routed name and lists the rest.
	f.owned, _ = register(t, store, "codex")
	nameChat(t, store, f.owned.ID, "bee")
	other, _ := register(t, store, "codex")
	nameChat(t, store, other.ID, "p-one")
	replaceChats(t, store, other.ID, f.owned.ID, "")
	// A chain: the names of every old chat reach the last chat.
	first := namedChat(t, store, "codex", "chain-a")
	second := namedChat(t, store, "codex", "chain-b")
	f.chain, _ = register(t, store, "codex")
	replaceChats(t, store, first.ID, second.ID, "")
	replaceChats(t, store, second.ID, f.chain.ID, "")
	// A chat with no name at all.
	f.bare, _ = register(t, store, "codex")
	// A name that an owner gave to one chat and another chat has as its native name.
	f.twin = namedChat(t, store, "codex", "twin-native")
	nameChat(t, store, f.twin.ID, "dup")
	f.dup = namedChat(t, store, "codex", "dup")
	// The same name twice for one chat (the owner's name and the name of the replacement) is one alias.
	f.zed = namedChat(t, store, "codex", "zed")
	dupe, _ := register(t, store, "codex")
	nameChat(t, store, dupe.ID, "dupe")
	replaceChats(t, store, dupe.ID, f.zed.ID, "dupe")
	// A chat that ended keeps its name reserved, but it is not listed and shows no alias.
	gone, _ := register(t, store, "codex")
	nameChat(t, store, gone.ID, "gone-name")
	gone.Retired, gone.State, gone.RetiredReason = true, model.StateRetired, "session_end"
	if err := store.locked(func() error { return store.saveSession(gone) }); err != nil {
		t.Fatal(err)
	}
	return f
}

// routingTable is what the router says, built without the alias code: for every
// name that is known anywhere, the chats that nameHolders reaches with it.
func routingTable(t *testing.T, s Store) map[string][]string {
	t.Helper()
	table := map[string][]string{}
	err := s.readLocked(func() error {
		sessions, err := s.sessions()
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, v := range sessions {
			known[v.Name] = true
		}
		owned, _, _ := readOwnerNames(s)
		for _, record := range owned {
			known[record.Name] = true
		}
		replaced, _, _ := readReplacements(s)
		for _, record := range replaced {
			known[record.Name] = true
		}
		delete(known, "")
		for name := range known {
			for _, holder := range nameHolders(s, sessions, name, "") {
				table[holder.ID] = append(table[holder.ID], name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for id := range table {
		sort.Strings(table[id])
	}
	return table
}

func TestTheListedNameAndTheAliasesAreTheRoutingTableOfEveryChat(t *testing.T) {
	f := newAliasFixture(t)
	list, err := f.store.ListWithAliases()
	sessions, aliases, skipped := list.Sessions, list.Aliases, list.Skipped
	if err != nil || skipped != 0 {
		t.Fatalf("list: skipped=%d err=%v", skipped, err)
	}
	if len(sessions) != 7 {
		t.Fatalf("listed %d chats, want 7 (the replaced and the ended ones are not listed)", len(sessions))
	}
	table := routingTable(t, f.store)
	listed := map[string]bool{}
	for _, v := range sessions {
		listed[v.ID] = true
		got := append([]string{}, aliases[v.ID]...)
		if !sort.StringsAreSorted(got) || slices.Contains(got, v.Name) || len(slices.Compact(slices.Clone(got))) != len(got) {
			t.Errorf("%s: aliases %q are not sorted, or repeat the name %q, or repeat a name", v.ID, got, v.Name)
		}
		all := got
		if v.Name != "" {
			all = append(all, v.Name)
		}
		sort.Strings(all)
		if !slices.Equal(all, table[v.ID]) {
			t.Errorf("%s: name %q + aliases %q = %q, the routing table has %q", v.ID, v.Name, got, all, table[v.ID])
		}
	}
	for id := range aliases {
		if !listed[id] {
			t.Errorf("aliases for %s, which is not listed", id)
		}
	}
	for id := range table {
		if !listed[id] {
			t.Errorf("the routing table reaches %s, which is not listed", id)
		}
	}
}

func TestEveryNameThatReachesOneChatCanBeUsedToSendToIt(t *testing.T) {
	f := newAliasFixture(t)
	list, err := f.store.ListWithAliases()
	sessions, aliases, _ := list.Sessions, list.Aliases, list.Skipped
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range sessions {
		for _, name := range append(append([]string{}, aliases[v.ID]...), v.Name) {
			if name == "" || name == "dup" {
				continue
			}
			if got := resolvedID(t, f.store, name); got != v.ID {
				t.Errorf("name %q listed for %s resolves to %s", name, v.ID, got)
			}
		}
	}
}

func TestTheAliasesOfTheFixtureAreTheNamesThatWereGiven(t *testing.T) {
	f := newAliasFixture(t)
	list, err := f.store.ListWithAliases()
	sessions, aliases, _ := list.Sessions, list.Aliases, list.Skipped
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, v := range sessions {
		names[v.ID] = v.Name
	}
	// all is every name that reaches the chat. A chat with a native name shows it. A chat without one
	// shows the first routed name; the replacement records are read in no fixed order, so the chain
	// chat may show either of its two names, and the other one is its alias.
	for _, c := range []struct {
		chat model.Session
		name string
		all  []string
	}{
		{f.native, "alpha", []string{"alpha", "legacy", "web-a"}},
		{f.owned, "bee", []string{"bee", "p-one"}},
		{f.chain, "", []string{"chain-a", "chain-b"}},
		{f.bare, "", nil},
		{f.twin, "twin-native", []string{"dup", "twin-native"}},
		{f.dup, "dup", []string{"dup"}},
		{f.zed, "zed", []string{"dupe", "zed"}},
	} {
		all := append([]string{}, aliases[c.chat.ID]...)
		if names[c.chat.ID] != "" {
			all = append(all, names[c.chat.ID])
		}
		sort.Strings(all)
		if (c.name != "" && names[c.chat.ID] != c.name) || !slices.Equal(all, c.all) {
			t.Errorf("%s: name %q aliases %q, want name %q and all names %q", c.chat.ID, names[c.chat.ID], aliases[c.chat.ID], c.name, c.all)
		}
	}
	// Two chats hold dup: one as its name, one as an alias. The router reaches both with it.
	if holders := routingTable(t, f.store); !slices.Contains(holders[f.twin.ID], "dup") || !slices.Contains(holders[f.dup.ID], "dup") {
		t.Fatalf("both chats must be reached by dup: %q", holders)
	}
}

func TestAStateWithoutNamesHasNoAliases(t *testing.T) {
	store := fixtureStore(t)
	register(t, store, "codex")
	list, err := store.ListWithAliases()
	sessions, aliases, _ := list.Sessions, list.Aliases, list.Skipped
	if err != nil || len(sessions) != 1 || len(aliases) != 0 {
		t.Fatalf("sessions=%d aliases=%v err=%v", len(sessions), aliases, err)
	}
}

func TestRecordsOfNamesThatCannotBeReadAreCounted(t *testing.T) {
	f := newAliasFixture(t)
	list, err := f.store.ListWithAliases()
	if err != nil || list.UnreadNames != 0 {
		t.Fatalf("a whole state: unread=%d err=%v", list.UnreadNames, err)
	}
	for _, folder := range []string{namesDir, replacementsDir} {
		if err := os.WriteFile(filepath.Join(f.store.dir, folder, "damaged.json"), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damaged, err := f.store.ListWithAliases()
	if err != nil || damaged.UnreadNames != 2 {
		t.Fatalf("two damaged records: unread=%d err=%v", damaged.UnreadNames, err)
	}
	if !maps.EqualFunc(list.Aliases, damaged.Aliases, slices.Equal) || len(damaged.Sessions) != len(list.Sessions) {
		t.Fatal("the names that can be read are still listed as before")
	}
	// A folder that cannot be trusted has no names at all, which is also a gap.
	if err := os.Chmod(filepath.Join(f.store.dir, namesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	open, err := f.store.ListWithAliases()
	if err != nil || open.UnreadNames != 2 {
		t.Fatalf("a names folder that is not private: unread=%d err=%v", open.UnreadNames, err)
	}
}
