package install_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/install"
)

// droppingSessionEnd is a declaration of a new version that stops writing the
// SessionEnd hook of Claude.
func droppingSessionEnd(binary, stateDir string) ([]install.ConfigFile, error) {
	files, err := declare(binary, stateDir)
	for _, file := range files {
		if file.Path == ".claude/settings.json" {
			delete(file.JSON["hooks"].(map[string]any), "SessionEnd")
		}
	}
	return files, err
}

// droppingEveryHook is a declaration of a new version that writes no hook of Claude.
func droppingEveryHook(binary, stateDir string) ([]install.ConfigFile, error) {
	files, err := declare(binary, stateDir)
	for _, file := range files {
		if file.Path == ".claude/settings.json" {
			delete(file.JSON, "hooks")
		}
	}
	return files, err
}

func upgradeDroppingEverything(t *testing.T, home, state string) map[string]any {
	t.Helper()
	if _, err := install.Manage(droppingEveryHook, install.Request{Action: "upgrade", Binary: "/new/zalki", StateDir: state, HomeDir: home, Apply: true}); err != nil {
		t.Fatal(err)
	}
	return ukDoc(t, filepath.Join(home, ".claude", "settings.json"))
}

func upgradeDropping(t *testing.T, home, state string) map[string]any {
	t.Helper()
	if _, err := install.Manage(droppingSessionEnd, install.Request{Action: "upgrade", Binary: "/new/zalki", StateDir: state, HomeDir: home, Apply: true}); err != nil {
		t.Fatal(err)
	}
	return ukDoc(t, filepath.Join(home, ".claude", "settings.json"))["hooks"].(map[string]any)
}

// A new version that stops writing an event the old install had: the upgrade
// removes the list that Zalki's entry emptied, as an uninstall does, and keeps
// upgrading the other events in place.
func TestUpgradeThatDropsAnEventRemovesTheListItEmptied(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	settings := filepath.Join(home, ".claude", "settings.json")
	if len(ukDoc(t, settings)["hooks"].(map[string]any)["SessionEnd"].([]any)) != 1 {
		t.Fatal("the install has no SessionEnd hook")
	}
	after := upgradeDropping(t, home, state)
	if _, present := after["SessionEnd"]; present {
		t.Fatalf("the list that Zalki emptied is still there: %v", after["SessionEnd"])
	}
	for event, entries := range after {
		list, _ := entries.([]any)
		if len(list) != 1 || !strings.Contains(marshalString(t, list), "/new/zalki") || strings.Contains(marshalString(t, list), "/old/zalki") {
			t.Errorf("event %s was not upgraded in place: %v", event, list)
		}
	}
}

// A list that holds an entry of the user stays, with that entry, when the
// upgrade takes Zalki's entry out of it.
func TestUpgradeThatDropsAnEventKeepsAListWithUserEntries(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	settings := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, settings)
	user := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "echo mine"}}}
	hooks := doc["hooks"].(map[string]any)
	hooks["SessionEnd"] = append(hooks["SessionEnd"].([]any), user)
	if err := writeJSON(settings, doc); err != nil {
		t.Fatal(err)
	}
	after := upgradeDropping(t, home, state)
	if !reflect.DeepEqual(after["SessionEnd"], []any{user}) {
		t.Fatalf("the user's entry did not stay alone in its list: %v", after["SessionEnd"])
	}
}

// A list that the user left empty is not Zalki's to remove: it was empty before
// the upgrade, so it stays.
func TestUpgradeThatDropsAnEventKeepsAListTheUserLeftEmpty(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	settings := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, settings)
	doc["hooks"].(map[string]any)["SessionEnd"] = []any{} // the user took the hook out by hand
	if err := writeJSON(settings, doc); err != nil {
		t.Fatal(err)
	}
	after := upgradeDropping(t, home, state)
	if list, present := after["SessionEnd"].([]any); !present || len(list) != 0 {
		t.Fatalf("the user's empty list changed: %v (present %v)", after["SessionEnd"], present)
	}
}

// When the new version writes no hook at all, the hooks object that held only
// Zalki's lists goes with them.
func TestUpgradeThatDropsEveryHookRemovesTheHooksObject(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	if after := upgradeDroppingEverything(t, home, state); after["hooks"] != nil {
		t.Fatalf("the hooks object that Zalki emptied is still there: %v", after["hooks"])
	}
}

// A hooks object that the user emptied by hand is not Zalki's to remove.
func TestUpgradeThatDropsEveryHookKeepsAHooksObjectTheUserLeftEmpty(t *testing.T) {
	home, state := ukInstalled(t, "/old/zalki")
	settings := filepath.Join(home, ".claude", "settings.json")
	doc := ukDoc(t, settings)
	doc["hooks"] = map[string]any{}
	if err := writeJSON(settings, doc); err != nil {
		t.Fatal(err)
	}
	after := upgradeDroppingEverything(t, home, state)
	if hooks, present := after["hooks"].(map[string]any); !present || len(hooks) != 0 {
		t.Fatalf("the user's empty hooks object changed: %v", after["hooks"])
	}
}
