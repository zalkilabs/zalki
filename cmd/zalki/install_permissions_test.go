package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

// The installer adds Zalki's hooks and its MCP server to each client. It never
// writes a permission rule: no allow list, no trust setting, no approval policy.
// The user decides that in the client, and the install notes say so.

// writtenFiles is the golden list of the files the installer writes in the client
// folders, with the top-level keys it adds to each one.
var writtenFiles = map[string][]string{
	".claude.json":                   {"mcpServers"},
	".claude/settings.json":          {"hooks"},
	".codex/config.toml":             {"mcp_servers"},
	".codex/hooks.json":              {"hooks"},
	".cursor/hooks.json":             {"hooks", "version"},
	".cursor/mcp.json":               {"mcpServers"},
	".gemini/config/hooks.json":      {"zalki"},
	".gemini/config/mcp_config.json": {"mcpServers"},
}

// permissionKeys are key names that carry a client permission or trust decision.
var permissionKeys = []string{
	"permissions", "allow", "deny", "ask", "allowedtools", "allowed_tools", "alwaysallow",
	"autoapprove", "autoapprovemcptools", "approval_policy", "sandbox_mode", "trust",
	"trust_level", "trusted", "enablemcpjsonservers", "enableallprojectmcpservers",
	"allowlist", "denylist",
}

const seededClaudeSettings = `{"model":"user-model","permissions":{"allow":["Bash(ls:*)"],"deny":["Read(.env)"]}}`
const seededCodexConfig = "approval_policy = \"on-request\"\n\n[projects.\"/work\"]\ntrust_level = \"untrusted\"\n"

func TestInstallerNeverWritesClientPermissionRules(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor", ".gemini/config")
	writeInstallFile(t, filepath.Join(home, ".claude", "settings.json"), seededClaudeSettings)
	writeInstallFile(t, filepath.Join(home, ".codex", "config.toml"), seededCodexConfig)
	before := map[string]map[string]bool{}
	for name := range writtenFiles {
		before[name] = configKeyPaths(t, filepath.Join(home, name))
	}
	state := filepath.Join(home, "state")
	if out, diagnostic, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatalf("install: %v\n%s%s", err, out, diagnostic)
	}
	for name, wantTop := range writtenFiles {
		checkAddedKeys(t, name, before[name], configKeyPaths(t, filepath.Join(home, name)), wantTop)
	}
	checkNothingElseWritten(t, home)
}

// checkAddedKeys compares the keys a file has after the install with the keys it
// had before: the top-level ones must be the golden ones, and none may be a
// permission key.
func checkAddedKeys(t *testing.T, name string, before, after map[string]bool, wantTop []string) {
	t.Helper()
	if len(after) == 0 {
		t.Errorf("%s: the installer wrote nothing", name)
	}
	var top []string
	for path := range after {
		if before[path] {
			continue
		}
		if !strings.Contains(path, "/") {
			top = append(top, path)
		}
		for _, part := range strings.Split(path, "/") {
			if slices.Contains(permissionKeys, strings.ToLower(part)) {
				t.Errorf("%s: the installer wrote the permission key %q (%s)", name, part, path)
			}
		}
	}
	slices.Sort(top)
	if !slices.Equal(top, wantTop) {
		t.Errorf("%s: the installer added the top-level keys %v, want %v", name, top, wantTop)
	}
}

func TestInstallerLeavesTheUsersPermissionRulesAsTheyWere(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor", ".gemini/config")
	writeInstallFile(t, filepath.Join(home, ".claude", "settings.json"), seededClaudeSettings)
	writeInstallFile(t, filepath.Join(home, ".codex", "config.toml"), seededCodexConfig)
	state := filepath.Join(home, "state")
	for range 2 {
		if out, diagnostic, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
			t.Fatalf("install: %v\n%s%s", err, out, diagnostic)
		}
	}
	var settings map[string]any
	readInstallJSON(t, filepath.Join(home, ".claude", "settings.json"), &settings)
	wantPermissions := map[string]any{"allow": []any{"Bash(ls:*)"}, "deny": []any{"Read(.env)"}}
	if !reflect.DeepEqual(settings["permissions"], wantPermissions) {
		t.Fatalf("the user's Claude permissions changed: %v", settings["permissions"])
	}
	if settings["model"] != "user-model" {
		t.Fatalf("the user's Claude model setting changed: %v", settings["model"])
	}
	var codex map[string]any
	data, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(data, &codex); err != nil {
		t.Fatal(err)
	}
	projects, _ := codex["projects"].(map[string]any)
	work, _ := projects["/work"].(map[string]any)
	if codex["approval_policy"] != "on-request" || work["trust_level"] != "untrusted" || len(projects) != 1 {
		t.Fatalf("the user's Codex approval and trust settings changed: %s", data)
	}
	server, _ := codex["mcp_servers"].(map[string]any)["zalki"].(map[string]any)
	if len(server) != 2 || server["command"] == nil || server["args"] == nil {
		t.Fatalf("the Codex server entry has more than a command and arguments: %v", server)
	}
}

func writeInstallFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readInstallJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// configKeyPaths returns every key of a JSON or TOML file as a "/"-joined path.
// A missing file has no keys.
func configKeyPaths(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if strings.HasSuffix(path, ".toml") {
		err = toml.Unmarshal(data, &value)
	} else {
		err = json.Unmarshal(data, &value)
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	paths := map[string]bool{}
	collectKeyPaths(value, "", paths)
	return paths
}

func collectKeyPaths(value any, prefix string, paths map[string]bool) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			path := key
			if prefix != "" {
				path = prefix + "/" + key
			}
			paths[path] = true
			collectKeyPaths(child, path, paths)
		}
	case []any:
		for _, child := range typed {
			collectKeyPaths(child, prefix, paths)
		}
	}
}

// checkNothingElseWritten fails when the install left a file outside the golden
// list, Zalki's own config and state, and the backups of the golden files.
func checkNothingElseWritten(t *testing.T, home string) {
	t.Helper()
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(home, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "state/") || strings.HasPrefix(rel, ".config/zalki/") || rel == ".zalki-install.lock" {
			return nil
		}
		for name := range writtenFiles {
			if strings.HasPrefix(rel, name) {
				return nil
			}
		}
		t.Errorf("the install wrote an unexpected file: %s", rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
