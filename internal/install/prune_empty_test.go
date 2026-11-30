package install_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// An uninstall removes the lists and objects that its own removal emptied, and
// keeps a list the user had, empty or not.
func TestUninstallKeepsAnEmptyListTheUserHadAndRemovesTheOnesItEmptied(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	path := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, path)
	hooks := doc["hooks"].(map[string]any)
	hooks["PreToolUse"] = []any{} // the user's own list, empty
	if err := writeJSON(path, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := uuUninstall(home, state, true); err != nil {
		t.Fatal(err)
	}
	after := ukDoc(t, path)
	want := map[string]any{"hooks": map[string]any{"PreToolUse": []any{}}}
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("settings after uninstall: %v, want %v", after, want)
	}
}

// A user's own servers and hooks stay; only the emptied containers go.
func TestUninstallKeepsTheServersObjectWhileTheUserHasAnotherServer(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	path := filepath.Join(home, ".claude.json")
	doc := ukDoc(t, path)
	doc["mcpServers"].(map[string]any)["mine"] = map[string]any{"command": "x"}
	if err := writeJSON(path, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := uuUninstall(home, state, true); err != nil {
		t.Fatal(err)
	}
	if got := ukDoc(t, path); !reflect.DeepEqual(got, map[string]any{"mcpServers": map[string]any{"mine": map[string]any{"command": "x"}}}) {
		t.Fatalf("after uninstall: %v", got)
	}
}

// An upgrade keeps its behaviour: the lists are rewritten in place, none removed.
func TestUpgradeStillKeepsEveryHookListItWrites(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	if err := ukUpgrade(home, state, "/new/zalki"); err != nil {
		t.Fatal(err)
	}
	hooks, _ := ukDoc(t, filepath.Join(home, ".claude", "settings.json"))["hooks"].(map[string]any)
	if len(hooks) < 5 {
		t.Fatalf("an upgrade lost hook lists: %v", hooks)
	}
	for event, entries := range hooks {
		if list, ok := entries.([]any); !ok || len(list) == 0 {
			t.Errorf("hook list %s after upgrade: %v", event, entries)
		}
	}
}

// A hook list that was already empty before the uninstall is the user's: it stays.
func TestUninstallKeepsARecordedHookListThatWasAlreadyEmpty(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	path := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, path)
	hooks := doc["hooks"].(map[string]any)
	hooks["Stop"] = []any{} // the user took the hook out by hand
	if err := writeJSON(path, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := uuUninstall(home, state, true); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"hooks": map[string]any{"Stop": []any{}}}
	if after := ukDoc(t, path); !reflect.DeepEqual(after, want) {
		t.Fatalf("settings after uninstall: %v, want %v", after, want)
	}
}

// The report names the backup of each changed file and of nothing else.
func TestUninstallReportNamesTheBackupOfEachChangedFile(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	preview, err := uuUninstall(home, state, false)
	if err != nil || len(preview.Backups) != 0 {
		t.Fatalf("a preview names backups: %v %v", preview.Backups, err)
	}
	report, err := uuUninstall(home, state, true)
	if err != nil || len(report.Paths) == 0 || len(report.Backups) != len(report.Paths) {
		t.Fatalf("paths %v, backups %v, err %v", report.Paths, report.Backups, err)
	}
	for _, path := range report.Paths {
		backup := report.Backups[path]
		if backup == "" || !strings.HasPrefix(backup, path+".zalki-backup-") {
			t.Errorf("%s: backup %q", path, backup)
		}
		if _, err := os.Stat(backup); err != nil {
			t.Errorf("%s: the backup is not there: %v", path, err)
		}
	}
}

// An empty hooks object or servers object that the user left is not Zalki's to remove.
func TestUninstallKeepsEmptyObjectsTheUserLeft(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	settings := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, settings)
	doc["hooks"] = map[string]any{} // the user took every hook out by hand
	if err := writeJSON(settings, doc); err != nil {
		t.Fatal(err)
	}
	servers := filepath.Join(home, ".claude.json")
	mcp := ukDoc(t, servers)
	mcp["mcpServers"] = map[string]any{} // and the server
	if err := writeJSON(servers, mcp); err != nil {
		t.Fatal(err)
	}
	if _, err := uuUninstall(home, state, true); err != nil {
		t.Fatal(err)
	}
	if got := ukDoc(t, settings); !reflect.DeepEqual(got, map[string]any{"hooks": map[string]any{}}) {
		t.Fatalf("settings after uninstall: %v", got)
	}
	if got := ukDoc(t, servers); !reflect.DeepEqual(got, map[string]any{"mcpServers": map[string]any{}}) {
		t.Fatalf("servers file after uninstall: %v", got)
	}
}
