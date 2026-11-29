package install_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/install"
)

// A client may rewrite its own settings file in its own key order, indent and
// ending. That does not make the file out of date: the installer compares what
// Zalki owns, not the bytes, and never reformats a file whose data is as wanted.

// clientStyle writes a JSON value the way another program might: keys in reverse
// order, four-space indent, no new line at the end.
func clientStyle(t *testing.T, raw string) string {
	t.Helper()
	var value any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	writeClientStyle(&b, value, 0)
	return b.String()
}

func writeClientStyle(b *strings.Builder, value any, depth int) {
	pad := strings.Repeat("    ", depth+1)
	switch v := value.(type) {
	case map[string]any:
		if len(v) == 0 {
			b.WriteString("{}")
			return
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(keys)))
		b.WriteString("{\n")
		for i, key := range keys {
			quoted, _ := json.Marshal(key)
			b.WriteString(pad + string(quoted) + ": ")
			writeClientStyle(b, v[key], depth+1)
			if i < len(keys)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat("    ", depth) + "}")
	case []any:
		if len(v) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, elem := range v {
			b.WriteString(pad)
			writeClientStyle(b, elem, depth+1)
			if i < len(v)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(strings.Repeat("    ", depth) + "]")
	default:
		encoded, _ := json.Marshal(v)
		b.Write(encoded)
	}
}

// installedForAllClients installs for every client, with the user's own settings,
// and returns the home and the JSON files the clients own.
func installedForAllClients(t *testing.T) (string, []string) {
	t.Helper()
	isolateConfigEnv(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	seedHome(t, home, goldenUserFiles)
	if _, err := install.Manage(clientAwareDeclare, goldenRequest(home, "install", goldenBinary)); err != nil {
		t.Fatal(err)
	}
	var files []string
	for name := range snapshotHome(t, home) {
		if strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, "state/") {
			files = append(files, name)
		}
	}
	slices.Sort(files)
	if len(files) < 7 {
		t.Fatalf("the install left %v, want the JSON files of all four clients", files)
	}
	return home, files
}

func TestAFileRewrittenInTheClientsOwnFormatIsNotOutOfDate(t *testing.T) {
	home, files := installedForAllClients(t)
	for _, name := range files {
		path := filepath.Join(home, filepath.FromSlash(name))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(clientStyle(t, string(raw))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := snapshotHome(t, home)
	preview := goldenRequest(home, "upgrade", goldenBinary)
	preview.Apply = false
	report, err := install.Manage(clientAwareDeclare, preview)
	if err != nil || len(report.Paths) != 0 {
		t.Fatalf("an upgrade preview lists %v (%v) for files whose data is as wanted", report.Paths, err)
	}
	if _, err := install.Manage(clientAwareDeclare, goldenRequest(home, "upgrade", goldenBinary)); err != nil {
		t.Fatal(err)
	}
	after := snapshotHome(t, home)
	for _, name := range files {
		if after[name] != before[name] {
			t.Errorf("%s was rewritten although its data was as wanted\nbefore:\n%s\nafter:\n%s", name, before[name], after[name])
		}
	}
}

// A Zalki entry that has to change (here: another binary) is found, and only it
// is changed: the user's keys keep their order and the file keeps its indent and
// its ending.
func TestAChangedZalkiEntryIsFixedWithoutReformattingTheFile(t *testing.T) {
	home, files := installedForAllClients(t)
	styled := map[string]string{}
	for _, name := range files {
		path := filepath.Join(home, filepath.FromSlash(name))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := clientStyle(t, string(raw))
		if strings.Contains(text, goldenBinary) {
			styled[name] = text
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(styled) < 5 {
		t.Fatalf("only %v hold the binary path", slices.Sorted(maps.Keys(styled)))
	}
	preview := goldenRequest(home, "upgrade", goldenNewBinary)
	preview.Apply = false
	report, err := install.Manage(clientAwareDeclare, preview)
	if err != nil {
		t.Fatal(err)
	}
	for name := range styled {
		if !slices.Contains(report.Paths, filepath.Join(home, filepath.FromSlash(name))) {
			t.Errorf("an upgrade preview lists %v, not %s, which holds the old binary", report.Paths, name)
		}
	}
	if _, err := install.Manage(clientAwareDeclare, goldenRequest(home, "upgrade", goldenNewBinary)); err != nil {
		t.Fatal(err)
	}
	after := snapshotHome(t, home)
	for name, before := range styled {
		checkClientFormatKept(t, name, before, after[name])
	}
}

// checkClientFormatKept: the Zalki entry is the new one, and the file is still
// in the client's format: four-space indent, keys in reverse order, no final new line.
func checkClientFormatKept(t *testing.T, name, before, got string) {
	t.Helper()
	if strings.Contains(got, goldenBinary) || !strings.Contains(got, goldenNewBinary) {
		t.Errorf("%s: the Zalki entry was not updated:\n%s", name, got)
	}
	if strings.HasSuffix(got, "\n") || !strings.HasPrefix(got, "{\n    \"") {
		t.Errorf("%s was reformatted:\n%s", name, got)
	}
	if was, now := firstKeys(before), firstKeys(got); !slices.Equal(was, now) {
		t.Errorf("%s: the order of the keys changed from %v to %v", name, was, now)
	}
}

// firstKeys returns the top-level keys of a JSON object in file order.
func firstKeys(text string) []string {
	decoder := json.NewDecoder(bytes.NewReader([]byte(text)))
	if _, err := decoder.Token(); err != nil {
		return nil
	}
	var keys []string
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return keys
		}
		keys = append(keys, token.(string))
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			return keys
		}
	}
	return keys
}

// A user's own hook group that follows the old Zalki group must keep its text
// when an upgrade changes the Zalki group: only Zalki's group is cut and added.
func TestAnUpgradeKeepsTheTextOfAUserHookGroupNextToTheZalkiGroup(t *testing.T) {
	home, _ := installedForAllClients(t)
	path := filepath.Join(home, ".claude", "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	hooks, _ := settings["hooks"].(map[string]any)
	if len(hooks) == 0 {
		t.Fatalf("no hooks in %s", raw)
	}
	for event, groups := range hooks {
		user := map[string]any{"matcher": "", "hooks": []any{map[string]any{"type": "command", "command": "user-own-" + event}}}
		hooks[event] = append(groups.([]any), user)
	}
	text, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	styled := clientStyle(t, string(text))
	if err := os.WriteFile(path, []byte(styled), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Manage(clientAwareDeclare, goldenRequest(home, "upgrade", goldenNewBinary)); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	group := regexp.MustCompile(`"matcher": "",\n\s*"hooks": \[\n\s*\{\n\s*"type": "command",\n\s*"command": "user-own-`)
	if got, want := len(group.FindAll(after, -1)), len(hooks); got != want || got == 0 {
		t.Fatalf("%d user hook groups keep their text, want %d:\n%s", got, want, after)
	}
	if strings.Contains(string(after), goldenBinary) || !strings.Contains(string(after), goldenNewBinary) {
		t.Fatalf("the Zalki group was not updated:\n%s", after)
	}
}
