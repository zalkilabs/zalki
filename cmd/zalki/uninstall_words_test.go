package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/install"
)

// userFiles are files the user already had in each client, with settings and
// hooks of their own. Uninstall has to give back exactly this data.
var userFiles = map[string]string{
	".claude.json":                   `{"mcpServers":{"mine":{"command":"x"}}}`,
	".claude/settings.json":          `{"theme":"mine","hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}`,
	".codex/config.toml":             "model = \"x\"\n\n[mcp_servers.mine]\ncommand = \"x\"\n",
	".codex/hooks.json":              `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo mine"}]}]}}`,
	".cursor/hooks.json":             `{"version":1,"hooks":{"stop":[{"command":"echo mine"}]}}`,
	".cursor/mcp.json":               `{"mcpServers":{"mine":{"command":"x"}}}`,
	".gemini/config/hooks.json":      `{"other":{"a":1}}`,
	".gemini/config/mcp_config.json": `{"mcpServers":{"mine":{"command":"x"}}}`,
}

// seedUserFiles writes the user's files into the home.
func seedUserFiles(t *testing.T, home string) {
	t.Helper()
	for name, text := range userFiles {
		path := filepath.Join(home, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// jsonData reads a JSON file as data.
func jsonData(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return data
}

// emptyContainer finds a list or object with nothing in it below the top level
// of a JSON value; it returns where, or "".
func emptyContainer(value any, where string) string {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			if found := emptyContainer(child, where+"."+key); found != "" {
				return found
			}
		}
		if where != "" && len(v) == 0 {
			return where
		}
	case []any:
		for _, child := range v {
			if found := emptyContainer(child, where+"[]"); found != "" {
				return found
			}
		}
		if len(v) == 0 {
			return where
		}
	}
	return ""
}

func TestUninstallPrintsWordsWithTheBackupsAndKeepsTheUsersData(t *testing.T) {
	home, state := cliEnv(t)
	seedClientDirs(t, home)
	seedUserFiles(t, home)
	if _, _, err := execute(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	installed := map[string][]byte{}
	for _, target := range configTargets(home) {
		raw, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		installed[target] = raw
	}
	out, diagnostic, err := execute(t, home, "", "uninstall", "--state", state, "--dry-run")
	if err != nil || diagnostic != "" || !strings.HasPrefix(out, "Preview only, nothing changed. It would remove Zalki from 11 files and keep a backup of each.\n  ") || !strings.HasSuffix(out, "Next: to apply, run the same command without --dry-run.\n") || strings.Contains(out, "backup:") {
		t.Fatalf("preview: %v %q %q", err, out, diagnostic)
	}
	out, diagnostic, err = execute(t, home, "", "uninstall", "--state", state, "--yes")
	if err != nil || diagnostic != "" || !strings.HasPrefix(out, "Done: removed Zalki from 11 files. Message history was kept.\n") || !strings.HasSuffix(out, "\nNext: restart your clients so they stop loading Zalki.\n") {
		t.Fatalf("uninstall: %v %q %q", err, out, diagnostic)
	}
	checkBackupsNamed(t, home, out, installed)
	checkUsersFilesBack(t, home)
}

// checkBackupsNamed checks that the output names, for each file, the backup the
// uninstall made, and that the backup holds the file as it was before.
func checkBackupsNamed(t *testing.T, home, out string, before map[string][]byte) {
	t.Helper()
	for _, target := range configTargets(home) {
		if strings.Contains(target, "/.grok/hooks/") || strings.Contains(target, "/.grok/skills/") {
			// A file that only Zalki wrote is removed without a backup.
			if line := "~/" + strings.TrimPrefix(target, home+"/"); !strings.Contains(out, line+"\n") || strings.Contains(out, line+" (backup") {
				t.Errorf("%s: the output must name the removed file and no backup:\n%s", target, out)
			}
			continue
		}
		// The install made a backup of each file the user had; the uninstall made another.
		found := ""
		backups, _ := filepath.Glob(target + ".zalki-backup-*")
		for _, backup := range backups {
			if strings.Contains(out, "(backup: ~/"+strings.TrimPrefix(backup, home+"/")+")") {
				found = backup
			}
		}
		line := "~/" + strings.TrimPrefix(target, home+"/") + " (backup: "
		if found == "" || !strings.Contains(out, line) {
			t.Errorf("%s: no backup of the uninstall named in the output:\n%s", target, out)
			continue
		}
		if kept, err := os.ReadFile(found); err != nil || !bytes.Equal(kept, before[target]) {
			t.Errorf("%s: the backup is not the file as it was before the uninstall", target)
		}
	}
}

// checkUsersFilesBack compares each file with what the user had before the
// install: the same data, and no empty list or object left by Zalki.
func checkUsersFilesBack(t *testing.T, home string) {
	t.Helper()
	for name, text := range userFiles {
		path := filepath.Join(home, filepath.FromSlash(name))
		if strings.HasSuffix(name, ".toml") {
			if got, err := os.ReadFile(path); err != nil || string(got) != text {
				t.Errorf("%s after install and uninstall:\n%s\nwant:\n%s (%v)", name, got, text, err)
			}
			continue
		}
		var want any
		if err := json.Unmarshal([]byte(text), &want); err != nil {
			t.Fatal(err)
		}
		got := jsonData(t, path)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s after install and uninstall: %v, want %v", name, got, want)
		}
		if where := emptyContainer(got, ""); where != "" {
			t.Errorf("%s: an empty container is left at %s", name, where)
		}
	}
}

// With no file of their own, the clients end up with no Zalki entry and no
// empty list or object below the top level.
func TestUninstallFromAFreshInstallLeavesNoEmptyContainers(t *testing.T) {
	home, state := cliEnv(t)
	seedClientDirs(t, home)
	if _, _, err := execute(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execute(t, home, "", "uninstall", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	for _, target := range configTargets(home) {
		raw, err := os.ReadFile(target)
		if os.IsNotExist(err) && strings.Contains(target, "/.grok/") {
			continue // the files that Zalki alone owns are removed whole
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "zalki") {
			t.Errorf("%s still names zalki:\n%s", target, raw)
		}
		if strings.HasSuffix(target, ".json") {
			if where := emptyContainer(jsonData(t, target), ""); where != "" {
				t.Errorf("%s: an empty container is left at %s", target, where)
			}
		}
	}
}

// --json prints the report as it always was: no backup names in it.
func TestUninstallJSONIsTheReportAsBefore(t *testing.T) {
	home, state := cliEnv(t)
	if _, _, err := execute(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	out, _, err := execute(t, home, "", "uninstall", "--state", state, "--yes", "--json")
	var report map[string]any
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || report["action"] != "uninstall" || report["dry_run"] != false || len(report["paths"].([]any)) != 11 || strings.Contains(out, "backup") {
		t.Fatalf("uninstall --json: %v %q", err, out)
	}
	for key := range report {
		if key != "action" && key != "dry_run" && key != "paths" && key != "notes" {
			t.Errorf("a new key in the JSON report: %s", key)
		}
	}
}

// The user's own keys that go with a removed entry are named in the words too.
func TestUninstallWordsNameTheUserKeysThatWentWithAnEntry(t *testing.T) {
	home, state := cliEnv(t)
	if _, _, err := execute(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, ".codex", "config.toml")
	text, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, append(text, []byte("default_tools_approval_mode = \"fixture-private-value\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := execute(t, home, "", "uninstall", "--state", state, "--yes")
	if err != nil || !strings.Contains(out, "(default_tools_approval_mode)") || strings.Contains(out, "fixture-private-value") {
		t.Fatalf("uninstall: %v\n%s", err, out)
	}
}

// The same on the real binary, in a temporary home with the files of all four
// clients: words, backups, nothing of Zalki and the user's data back.
func TestUninstallWithTheRealBinary(t *testing.T) {
	binary := checkRealBinary(t)
	home := configTestHome(t)
	t.Setenv("HOME", home)
	for _, name := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "ZALKI_CONFIG", "ZALKI_STATE"} {
		t.Setenv(name, "")
	}
	seedClientDirs(t, home)
	seedUserFiles(t, home)
	state := filepath.Join(home, "state")
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), binary, append(args, "--state", state)...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v\n%s\n%s", args, err, stdout.String(), stderr.String())
		}
		return stdout.String()
	}
	run("install", "--yes")
	out := run("uninstall", "--yes")
	if !strings.HasPrefix(out, "Done: removed Zalki from 11 files. Message history was kept.\n") || strings.Count(out, "(backup: ~/") != 9 || !strings.HasSuffix(out, "Next: restart your clients so they stop loading Zalki.\n") {
		t.Fatalf("uninstall output:\n%s", out)
	}
	checkUsersFilesBack(t, home)
	var report install.Report
	if err := json.Unmarshal([]byte(run("uninstall", "--yes", "--json")), &report); err != nil || len(report.Paths) != 0 {
		t.Fatalf("a second uninstall: %v %+v", err, report)
	}
}
