package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/install"
)

// grokInstallRun is one client, one home and the installer's declarations for it.
type grokInstallRun struct {
	t       *testing.T
	home    string
	declare install.Declare
}

func newGrokInstallRun(t *testing.T, dirs ...string) grokInstallRun {
	t.Helper()
	registry, err := agent.NewRegistry(grok.New())
	if err != nil {
		t.Fatal(err)
	}
	home := presenceHome(t, dirs...)
	return grokInstallRun{t: t, home: home, declare: installDeclarations(registry, filepath.Join(home, "zalki.json"))}
}

func (run grokInstallRun) request(action string) install.Request {
	return install.Request{Action: action, Binary: "/opt/homebrew/bin/zalki", StateDir: filepath.Join(run.home, "state"), HomeDir: run.home, Apply: true,
		FindExecutable: func(string) bool { return true }}
}

func (run grokInstallRun) manage(action string) install.Report {
	run.t.Helper()
	report, err := install.Manage(run.declare, run.request(action))
	if err != nil {
		run.t.Fatal(err)
	}
	return report
}

func (run grokInstallRun) path(elements ...string) string {
	return filepath.Join(append([]string{run.home, ".grok"}, elements...)...)
}

// The installer writes the three files of the client with the registry that holds the adapter (it is not
// offered to users yet, so the built-in registry does not hold it), and removes exactly those on uninstall.
func TestGrokBuildFilesAreWrittenAndRemovedWithTheirFolders(t *testing.T) {
	run := newGrokInstallRun(t, ".grok")
	const theirs = "model = \"x\"\n"
	if err := os.WriteFile(run.path("config.toml"), []byte(theirs), 0o600); err != nil {
		t.Fatal(err)
	}
	run.manage("install")
	hooks := readFile(t, run.path("hooks", "zalki.json"))
	skill := readFile(t, run.path("skills", "zalki-connect", "SKILL.md"))
	if strings.Count(hooks, "'hook' '--agent' 'grok'") != 7 || !strings.Contains(readFile(t, run.path("config.toml")), "[mcp_servers.zalki]") {
		t.Fatalf("hook file or MCP block is not as declared:\n%s", hooks)
	}
	if !strings.Contains(skill, "name: zalki-connect") || !strings.Contains(skill, "begins with `/opt/homebrew/bin/zalki grok-listen`") || !strings.Contains(skill, "disable-model-invocation: true") {
		t.Fatalf("command file: %s", skill)
	}
	// A second install changes nothing; an upgrade with the same text changes nothing.
	for _, action := range []string{"install", "upgrade"} {
		if report := run.manage(action); len(report.Paths) != 0 {
			t.Fatalf("%s must change nothing: %+v", action, report)
		}
	}
	run.manage("uninstall")
	for _, gone := range [][]string{{"hooks", "zalki.json"}, {"skills", "zalki-connect", "SKILL.md"}, {"skills", "zalki-connect"}} {
		if _, err := os.Stat(run.path(gone...)); !os.IsNotExist(err) {
			t.Errorf("%s is still there after uninstall (%v)", run.path(gone...), err)
		}
	}
	// The client's own folders stay, empty as they are: only the folder named for zalki goes.
	for _, kept := range [][]string{{"hooks"}, {"skills"}} {
		if info, err := os.Stat(run.path(kept...)); err != nil || !info.IsDir() {
			t.Errorf("%s was removed (%v)", run.path(kept...), err)
		}
	}
	if got := readFile(t, run.path("config.toml")); got != theirs {
		t.Fatalf("uninstall must leave exactly the user's settings, got %q", got)
	}
}

// A command file of the user's with the same name is not overwritten, and an edited one is not removed.
func TestGrokBuildCommandFileOfTheUserIsKept(t *testing.T) {
	run := newGrokInstallRun(t, ".grok/skills/zalki-connect")
	mine := run.path("skills", "zalki-connect", "SKILL.md")
	if err := os.WriteFile(mine, []byte("my own command\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := install.Manage(run.declare, run.request("install"))
	if readFile(t, mine) != "my own command\n" {
		t.Fatalf("the user's command file was changed: %q", readFile(t, mine))
	}
	if err == nil && len(report.Skipped) == 0 {
		t.Fatalf("the client must be skipped with a reason, not configured over the user's file: %+v", report)
	}
	if _, statErr := os.Stat(run.path("hooks", "zalki.json")); !os.IsNotExist(statErr) {
		t.Fatal("a client that was skipped must not get a partial install")
	}
}

// The command folder of the client is a link into the user's dotfiles: install writes through it, uninstall
// removes only zalki's file; the link, the dotfiles folder and the user's other files stay.
func TestGrokBuildUninstallLeavesASymlinkedCommandFolderAlone(t *testing.T) {
	run := newGrokInstallRun(t, ".grok/skills")
	target := filepath.Join(t.TempDir(), "dotfiles", "zalki-connect")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(target, "NOTES.md")
	if err := os.WriteFile(mine, []byte("my notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := run.path("skills", "zalki-connect")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	run.manage("install")
	if !strings.Contains(readFile(t, filepath.Join(target, "SKILL.md")), "name: zalki-connect") {
		t.Fatal("the command file was not written through the link")
	}
	run.manage("uninstall")
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the user's link was removed: %v", err)
	}
	if readFile(t, mine) != "my notes\n" {
		t.Fatal("a file of the user's in the linked folder was changed")
	}
	if _, err := os.Stat(filepath.Join(target, "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("zalki's command file is still in the linked folder: %v", err)
	}
}

// The MCP server is started for a client by its config; a client that has no tools of its own is refused,
// and a server with no client flag is the common one.
func TestTheMCPCommandRefusesAnUnknownClient(t *testing.T) {
	home := presenceHome(t)
	for _, client := range []string{"other", "Grok", "claude"} {
		_, diagnostic, err := executeBare(t, home, "", "mcp", "--client", client)
		if err == nil || !strings.Contains(err.Error()+diagnostic, "unsupported client for the MCP server") {
			t.Errorf("--client %s: %v %q", client, err, diagnostic)
		}
	}
}

// closingBuffer is a write end that can be read while the command still runs.
type closingBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *closingBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.Write(p)
}

func (*closingBuffer) Close() error { return nil }

func (b *closingBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.data.String()
}

// toolNamesOfTheMCPCommand starts the MCP command with the given arguments, asks for the tool list over its
// standard input, ends the input when the answer is there, and returns the names the answer holds.
func toolNamesOfTheMCPCommand(t *testing.T, args ...string) []string {
	t.Helper()
	home := presenceHome(t)
	requests := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"
	input, feed := io.Pipe()
	output := &closingBuffer{}
	go func() {
		_, _ = io.WriteString(feed, requests)
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && !strings.Contains(output.String(), `"id":2`); {
			time.Sleep(20 * time.Millisecond)
		}
		_ = feed.Close()
	}()
	cmd := newRootCommand(home)
	cmd.SetIn(input)
	cmd.SetOut(output)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{"mcp", "--state", filepath.Join(home, "state")}, args...))
	_ = cmd.ExecuteContext(t.Context())
	var names []string
	for _, line := range strings.Split(output.String(), "\n") {
		var reply struct {
			ID     int `json:"id"`
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &reply) == nil && reply.ID == 2 {
			for _, tool := range reply.Result.Tools {
				names = append(names, tool.Name)
			}
		}
	}
	return names
}

// The option of the MCP command reaches the server: with it the client's own tools are listed, without it
// the common tools only.
func TestTheMCPCommandServesTheToolsOfItsClient(t *testing.T) {
	with, without := toolNamesOfTheMCPCommand(t, "--client", "grok"), toolNamesOfTheMCPCommand(t)
	if len(without) == 0 || slices.Contains(without, "connect") || !slices.Contains(without, "send_message") {
		t.Fatalf("the common server lists %v", without)
	}
	if slices.Contains(without, "listen") || !slices.Contains(with, "connect") || !slices.Contains(with, "listen") || len(with) != len(without)+2 {
		t.Fatalf("the server for the client lists %v, the common one %v", with, without)
	}
}
