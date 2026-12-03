package install

import (
	"path/filepath"
	"testing"
)

func TestRelocatedKeepsThePathBelowTheFirstFolder(t *testing.T) {
	for path, want := range map[string]string{
		".claude/settings.json":  "settings.json",
		".claude.json":           ".claude.json",
		".codex/config.toml":     "config.toml",
		".grok/hooks/zalki.json": filepath.Join("hooks", "zalki.json"),
		".grok/config.toml":      "config.toml",
	} {
		if got := relocated(path); got != want {
			t.Fatalf("%s moves to %q, want %q", path, got, want)
		}
	}
}

func TestTargetFollowsTheClientRootForANestedFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GROK_HOME", root)
	file := ConfigFile{Path: ".grok/hooks/zalki.json", ConfigRootEnv: "GROK_HOME"}
	got, err := file.target("/home/user")
	if err != nil || got != filepath.Join(root, "hooks", "zalki.json") {
		t.Fatalf("a nested file did not follow the root: %q %v", got, err)
	}
	t.Setenv("GROK_HOME", "")
	if got, _ := file.target("/home/user"); got != filepath.Join("/home/user", ".grok", "hooks", "zalki.json") {
		t.Fatalf("default target: %q", got)
	}
}
