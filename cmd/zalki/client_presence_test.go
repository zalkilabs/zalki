package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the commands in a home that holds only the clients they name.
// No command is found on the path, so a client is present only when its
// configuration directory is.

func presenceHome(t *testing.T, dirs ...string) string {
	t.Helper()
	for _, name := range []string{"ZALKI_CONFIG", "ZALKI_STATE", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "ZALKI_LOG_LEVEL", "ZALKI_LOG_FILE", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

const laterClientLine = "If you install another supported client later, run zalki install again.\n"

func TestInstallConfiguresOnlyTheClientsThatAreThere(t *testing.T) {
	home := presenceHome(t, ".claude")
	state := filepath.Join(home, "state")
	out, diagnostic, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	want := defaultConfigLine(home) +
		"Updated: " + filepath.Join(home, ".claude.json") + "\n" +
		"Updated: " + filepath.Join(home, ".claude", "settings.json") + "\n" +
		laterClientLine +
		installNextNoStepsNote
	if err != nil || diagnostic != "" || out != want {
		t.Fatalf("out %q\nwant %q\ndiagnostic %q, error %v", out, want, diagnostic, err)
	}
	for _, name := range []string{".codex", ".cursor"} {
		if _, err := os.Stat(filepath.Join(home, name)); !os.IsNotExist(err) {
			t.Fatalf("%s was created for a client that is not there (%v)", name, err)
		}
	}
	// No line about the trust of Codex hooks: Codex is not configured.
	if strings.Contains(out, "/hooks") {
		t.Fatalf("output has a notice of a client that was not configured: %q", out)
	}
}

func TestInstallSaysPlainlyWhenNoClientIsThere(t *testing.T) {
	home := presenceHome(t)
	out, _, err := executeBare(t, home, "", "install", "--state", filepath.Join(home, "state"), "--yes")
	const want = "No supported client found: Antigravity, Claude, Codex, Cursor, Grok Build. Install one, then run zalki install."
	if err == nil || err.Error() != want || out != "" {
		t.Fatalf("error %v, output %q; want %q and no output", err, out, want)
	}
	entries, _ := os.ReadDir(home)
	if len(entries) != 0 {
		t.Fatalf("a refused install wrote %v", entries)
	}
}

// One broken file skips its client with the file and the reason, the others are configured, and the exit is not zero.
func TestInstallSkipsAClientWhoseFileCannotBeUsed(t *testing.T) {
	home := presenceHome(t, ".claude", ".codex", ".cursor")
	broken := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(broken, []byte(`{"mcpServers": {"a": 1 "b": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", filepath.Join(home, "state"), "--yes")
	if err == nil || !strings.HasPrefix(err.Error(), "skipped Claude:") {
		t.Fatalf("error %v; want a non-zero exit that names the skipped client", err)
	}
	for _, want := range []string{
		"Skipped Claude: " + broken + ": invalid character '\"' after object key:value pair.\n",
		"Next: fix the file named above and run zalki install again; then restart your clients (or start new sessions), do the steps below, then run zalki doctor.\n",
		"Updated: " + filepath.Join(home, ".codex", "hooks.json") + "\n",
		"Updated: " + filepath.Join(home, ".cursor", "mcp.json") + "\n",
		"Codex: restart Codex, open /hooks, trust the zalki hooks",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if raw, _ := os.ReadFile(broken); string(raw) != `{"mcpServers": {"a": 1 "b": 2}}` {
		t.Fatalf("the unusable file was changed: %q", raw)
	}
	if n := strings.Count(out, "Next:"); n != 1 {
		t.Fatalf("a run that skips a client and changes files has %d Next lines, want one:\n%s", n, out)
	}
}

// The preview and the upgrade tell the same story; the preview exits non-zero only for an unusable file.
func TestUpgradePreviewSaysNothingAboutClientsThatAreNotThere(t *testing.T) {
	home := presenceHome(t, ".claude")
	out, _, err := executeBare(t, home, "", "upgrade", "--dry-run", "--config-only", "--state", filepath.Join(home, "state"))
	var report struct {
		Notes []string `json:"notes"`
		Paths []string `json:"paths"`
	}
	if err != nil || json.Unmarshal([]byte(out), &report) != nil {
		t.Fatalf("output %q, error %v", out, err)
	}
	if len(report.Notes) != 0 || len(report.Paths) != 2 {
		t.Fatalf("notes %q, paths %q", report.Notes, report.Paths)
	}
}

func TestUninstallRemovesWhatTheRecordNamesWhateverIsThere(t *testing.T) {
	home := presenceHome(t, ".claude", ".cursor")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "uninstall", "--state", state, "--yes", "--json")
	var report struct {
		Paths []string `json:"paths"`
	}
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Paths) != 4 {
		t.Fatalf("output %q, error %v; want the four files the record names", out, err)
	}
	if _, err := os.Stat(filepath.Join(state, "installation.json")); !os.IsNotExist(err) {
		t.Fatalf("the record is still there (%v)", err)
	}
}

// Every command that skips a client because its file cannot be used says so and exits non-zero.
func TestEveryCommandExitsNonZeroForAnUnusableFile(t *testing.T) {
	for name, args := range map[string][]string{
		"upgrade":         {"upgrade", "--config-only"},
		"upgrade preview": {"upgrade", "--dry-run", "--config-only"},
		"uninstall":       {"uninstall", "--yes"},
		"uninstall plan":  {"uninstall", "--dry-run"},
	} {
		t.Run(name, func(t *testing.T) {
			home := presenceHome(t, ".claude", ".cursor")
			state := filepath.Join(home, "state")
			if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".cursor", "mcp.json"), []byte(`{"mcpServers": `), 0o600); err != nil {
				t.Fatal(err)
			}
			_, diagnostic, err := executeBare(t, home, "", append(append([]string{}, args...), "--state", state)...)
			if err == nil || !strings.HasPrefix(err.Error(), "skipped Cursor:") {
				t.Fatalf("error %v (stderr %q); want a non-zero exit that names the skipped client", err, diagnostic)
			}
		})
	}
}

// The hint tells the user to run the same command again, and that works: after the file is fixed, install configures the client that was skipped.
func TestTheHintAfterASkippedInstallWorks(t *testing.T) {
	home := presenceHome(t, ".claude", ".cursor")
	state := filepath.Join(home, "state")
	broken := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(broken, []byte(`{"hooks": `), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err == nil || !strings.Contains(out, "Next: fix the file named above and run zalki install again;") {
		t.Fatalf("error %v, output %q", err, out)
	}
	if err := os.WriteFile(broken, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatalf("the command named by the hint failed: %v", err)
	}
	if raw, _ := os.ReadFile(broken); !strings.Contains(string(raw), "hook") {
		t.Fatalf("install did not configure the client that was skipped: %q", raw)
	}
}

// When the only client that is there has a file that cannot be used, nothing is
// configured: no line of another client's notice is printed, the run exits 1, and
// the same command works after the fix.
func TestInstallWhereTheOnlyClientIsSkippedPrintsNoNoticeAndWorksAfterTheFix(t *testing.T) {
	home := presenceHome(t, ".cursor")
	state := filepath.Join(home, "state")
	broken := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.WriteFile(broken, []byte(`{bad`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "install", "--state", state, "--yes")
	if err == nil || !strings.Contains(out, "Skipped Cursor: ") || strings.Contains(out, "/hooks") {
		t.Fatalf("error %v, output %q; want Cursor skipped and no notice of Codex", err, out)
	}
	if err := os.WriteFile(broken, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil || !strings.Contains(out, "Updated: "+broken) {
		t.Fatalf("after the fix: error %v, output %q", err, out)
	}
}

// A plain file where a client keeps its folder (here ~/.cursor) is not a client that
// is there: the other clients are configured and the run succeeds.
func TestInstallWithAPlainFileInPlaceOfAClientFolderSucceeds(t *testing.T) {
	home := presenceHome(t, ".claude")
	if err := os.WriteFile(filepath.Join(home, ".cursor"), []byte("not a folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, diagnostic, err := executeBare(t, home, "", "install", "--state", filepath.Join(home, "state"), "--yes")
	if err != nil || diagnostic != "" || !strings.Contains(out, "Updated: "+filepath.Join(home, ".claude.json")) || !strings.Contains(out, laterClientLine) {
		t.Fatalf("error %v, output %q, diagnostic %q", err, out, diagnostic)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, ".cursor")); string(raw) != "not a folder" {
		t.Fatalf("the plain file was changed: %q", raw)
	}
}

// Only an install mentions clients that are not on this machine, and no output
// asks the user to install one when a client is already set up. With no client
// at all, both commands still say so.
func TestOnlyInstallMentionsClientsThatAreNotThere(t *testing.T) {
	home := presenceHome(t, ".claude")
	state := filepath.Join(home, "state")
	for _, c := range []struct {
		args  []string
		lines int
	}{
		{[]string{"install", "--state", state, "--dry-run"}, 1},
		{[]string{"install", "--state", state, "--yes"}, 1},
		{[]string{"upgrade", "--config-only", "--state", state}, 0},
		{[]string{"upgrade", "--config-only", "--state", state, "--dry-run"}, 0},
	} {
		out, diagnostic, err := executeBare(t, home, "", c.args...)
		all := out + diagnostic
		if err != nil || strings.Count(all, "another supported client") != c.lines || strings.Contains(all, "Not found") || strings.Contains(all, "Install one") {
			t.Fatalf("%v: %v, want %d line about other clients:\n%s", c.args, err, c.lines, all)
		}
	}
	empty := presenceHome(t)
	for _, args := range [][]string{{"install", "--yes"}, {"upgrade", "--config-only"}} {
		out, diagnostic, err := executeBare(t, empty, "", append(args, "--state", filepath.Join(empty, "state"))...)
		if err == nil || !strings.Contains(out+diagnostic+err.Error(), "No supported client found: ") {
			t.Fatalf("%v with no client: %v\n%s%s", args, err, out, diagnostic)
		}
	}
}

// A client that is skipped is said once: one summary of what was configured and
// what was skipped (with the reason), and one next step. The upgrade does not
// say "the file named above", and the error adds no line of its own.
func TestUpgradeSaysOnceWhichClientWasSkipped(t *testing.T) {
	home := presenceHome(t, ".claude", ".cursor")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(home, ".cursor", "mcp.json")
	if err := os.WriteFile(broken, []byte(`{"mcpServers": `), 0o600); err != nil {
		t.Fatal(err)
	}
	out, diagnostic, err := executeBare(t, home, "", "upgrade", "--config-only", "--state", state)
	if err == nil || !errors.Is(err, errReported) || !strings.HasPrefix(err.Error(), "skipped Cursor:") {
		t.Fatalf("error %v; want a non-zero exit that names the skipped client and prints nothing more", err)
	}
	if out != configOnlyDone+"\n" {
		t.Fatalf("output %q", out)
	}
	want := "Configured: Claude. Skipped: Cursor (" + broken + ": settings must be a JSON object).\n" +
		"Next: fix that file, then run zalki upgrade --config-only.\n"
	if diagnostic != want {
		t.Fatalf("diagnostic:\n%s\nwant:\n%s", diagnostic, want)
	}
	for _, text := range []string{"Skipped Cursor:", "named above", "refreshing configuration failed"} {
		if strings.Contains(diagnostic+out, text) {
			t.Fatalf("the skip is said again (%q):\n%s", text, diagnostic)
		}
	}
}

// The internal finish step of an upgrade ends with its own exit status when a
// client was skipped, and the old build that started it adds no failure text.
func TestFinishStepOfAnUpgradeSkippingAClientHasItsOwnExitStatus(t *testing.T) {
	home := presenceHome(t, ".claude", ".cursor")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".cursor", "mcp.json"), []byte(`{"mcpServers": `), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := executeBare(t, home, "", "upgrade", "--finish-upgrade", "--state", state)
	if out != upgradeSuccess+"\n" || err != errSkippedAfterUpgrade || commandExitCode(err) != exitSkippedClients { //nolint:errorlint // The exit status is chosen by identity.
		t.Fatalf("output %q, error %v, exit status %d", out, err, commandExitCode(err))
	}
	skipped := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 4").Run()
	if got := finishError(skipped); !errors.Is(got, errReported) || strings.Contains(got.Error(), "refreshing configuration failed") {
		t.Fatalf("a skipped client was reported as a failure: %v", got)
	}
	failed := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 1").Run()
	if got := finishError(failed); errors.Is(got, errReported) || !strings.Contains(got.Error(), "refreshing configuration failed") {
		t.Fatalf("a real failure lost its message: %v", got)
	}
}

// An upgrade that changes the Codex hook file prints the step that trusts the
// hooks again, as install does. An upgrade that changes nothing prints no notice.
func TestUpgradeTellsToTrustTheCodexHooksItChanged(t *testing.T) {
	home := presenceHome(t, ".codex", ".cursor")
	state := filepath.Join(home, "state")
	if _, _, err := executeBare(t, home, "", "install", "--state", state, "--yes"); err != nil {
		t.Fatal(err)
	}
	const trust = "Codex: restart Codex, open /hooks, trust the zalki hooks"
	if err := os.Remove(filepath.Join(home, ".codex", "hooks.json")); err != nil {
		t.Fatal(err)
	}
	out, diagnostic, err := executeBare(t, home, "", "upgrade", "--config-only", "--state", state)
	if err != nil || out != configOnlyDone+"\n" || strings.Count(diagnostic, trust) != 1 {
		t.Fatalf("error %v, output %q, diagnostic:\n%s", err, out, diagnostic)
	}
	_, diagnostic, err = executeBare(t, home, "", "upgrade", "--config-only", "--state", state)
	if err != nil || strings.Contains(diagnostic, trust) {
		t.Fatalf("an upgrade that changed nothing printed the trust step (%v):\n%s", err, diagnostic)
	}
	// Only the client whose files changed gets its notice.
	if err := os.WriteFile(filepath.Join(home, ".cursor", "hooks.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, diagnostic, err = executeBare(t, home, "", "upgrade", "--config-only", "--state", state)
	if err != nil || strings.Contains(diagnostic, trust) {
		t.Fatalf("a Cursor change printed the Codex notice (%v):\n%s", err, diagnostic)
	}
}

// onlyInstallNotices says whether every line of text is the install notice of a
// client: an upgrade that changes a client's files prints that notice.
func onlyInstallNotices(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		if line != "" && !strings.HasPrefix(line, "Antigravity: restart agy") && !strings.HasPrefix(line, "Codex: restart Codex") && !strings.HasPrefix(line, "Cursor: in each new chat") && !strings.HasPrefix(line, "Grok Build: the client asks") {
			return false
		}
	}
	return true
}
