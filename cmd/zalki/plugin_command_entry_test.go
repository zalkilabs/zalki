package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func ownerEntryFixture(t *testing.T, name, script string, args ...string) (bus.Store, string) {
	t.Helper()
	store, _ := pluginOwnerFixture(t)
	binary := filepath.Join(t.TempDir(), "owner-command")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := pluginfeed.NewPluginFeed(store, name).AddExternalPlugin(binary, args); err != nil {
		t.Fatal(err)
	}
	return store, binary
}

func ownerEntryCLI(t *testing.T, state string, input *os.File, argv ...string) (string, string, int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), checkRealBinary(t), append([]string{"--state", state, "--log-level", "off"}, argv...)...)
	cmd.Env = append(os.Environ(), "ZALKI_ACTOR=", "ZALKI_CAPABILITY=")
	cmd.Stdin = input
	var output, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &diagnostic
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return output.String(), diagnostic.String(), exit.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return output.String(), diagnostic.String(), 0
}

func TestPluginCommandEntryKeepsLiteralArgumentsAndStreams(t *testing.T) {
	checkRealBinary(t)
	script := `printf 'cwd=<%s>\n' "$PWD"
printf 'sentinel=<%s>\n' "$ZALKI_OWNER_COMMAND_TEST"
printf 'arg=<%s>\n' "$@"
/bin/cat
printf 'child stderr\n' >&2
exit 23
`
	store, _ := ownerEntryFixture(t, "demo", script, "installed prefix")
	t.Setenv("ZALKI_OWNER_COMMAND_TEST", "fixture value")
	input, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := input.WriteString("terminal input\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(store.Dir(), "plugins", "demo.json")
	before, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"demo", "--help", "", "literal space", "$HOME", "$(not-executed)", "--state", "plugin value", "--"}
	out, diagnostic, code := ownerEntryCLI(t, store.Dir(), input, args...)
	var want strings.Builder
	want.WriteString("cwd=<" + filepath.Join(store.Dir(), "plugins", "demo.data") + ">\nsentinel=<fixture value>\n")
	for _, a := range append([]string{"installed prefix"}, args[1:]...) {
		want.WriteString("arg=<" + a + ">\n")
	}
	want.WriteString("terminal input\n")
	if out != want.String() || diagnostic != "child stderr\n" || code != 23 {
		t.Fatalf("literal foreground command: code=%d stdout=%q stderr=%q", code, out, diagnostic)
	}
	after, err := os.ReadFile(recordPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("foreground changed installation/grants", err)
	}
	lease, err := pluginfeed.NewPluginFeed(store, "demo").AcquirePluginLease()
	if err != nil {
		t.Fatal("foreground retained a serving lease", err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"demo.outbox", "demo.data/inbox.json"} {
		if _, err := os.Lstat(filepath.Join(store.Dir(), "plugins", path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("foreground opened serving state", path, err)
		}
	}
}

func TestPluginCommandEntryKeepsBuiltinsAndAliasesReserved(t *testing.T) {
	checkRealBinary(t)
	root := newRootCommand(t.TempDir())
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	for _, command := range root.Commands() {
		for _, name := range append([]string{command.Name()}, command.Aliases...) {
			t.Run(name, func(t *testing.T) {
				if !pluginRecordName.MatchString(name + ".json") {
					t.Fatal("fixture name", name)
				}
				store, _ := ownerEntryFixture(t, name, "printf 'PLUGIN MUST NOT RUN\n'\n")
				out, diagnostic, code := ownerEntryCLI(t, store.Dir(), nil, name, "--definitely-unknown-flag")
				if strings.Contains(out+diagnostic, "PLUGIN MUST NOT RUN") || code == 0 {
					t.Fatal("built-in parser fell through", name, code, out, diagnostic)
				}
			})
		}
	}
}

func TestPluginCommandEntryDoesNotResolvePATHOrCreateUnknownState(t *testing.T) {
	checkRealBinary(t)
	folder := t.TempDir()
	file := filepath.Join(folder, "not-installed")
	if err := os.WriteFile(file, []byte("#!/bin/sh\nprintf 'PATH MUST NOT RUN\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder+":"+os.Getenv("PATH"))
	state := filepath.Join(t.TempDir(), "absent")
	out, diagnostic, code := ownerEntryCLI(t, state, nil, "not-installed", "command")
	if code == 0 || out != "" || !strings.Contains(diagnostic, "unknown command") {
		t.Fatal(code, out, diagnostic)
	}
	if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unknown command created state", err)
	}
}

func TestPluginCommandEntryRefusesIdentifiedChatWithTerminal(t *testing.T) {
	binary := checkRealBinary(t)
	store, _ := ownerEntryFixture(t, "demo", "printf 'MUST NOT RUN\n'\n")
	master, slavePath, err := openTestPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	if !isInstallTerminal(slave) {
		t.Fatal("fixture is not a real terminal")
	}
	cmd := exec.CommandContext(t.Context(), binary, "--state", store.Dir(), "--log-level", "off", "demo", "setup")
	cmd.Env = append(os.Environ(), "ZALKI_ACTOR=codex:00000000-0000-4000-8000-000000000001")
	cmd.Stdin = slave
	raw, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(raw), "MUST NOT RUN") || !strings.Contains(string(raw), "ask the owner to run zalki demo in their own terminal") {
		t.Fatal("identified chat used terminal convention", string(raw), err)
	}
}

func TestPluginCommandEntryRefusesChangedAndNonregularArtifact(t *testing.T) {
	checkRealBinary(t)
	for _, kind := range []string{"changed", "link", "directory"} {
		t.Run(kind, func(t *testing.T) {
			store, file := ownerEntryFixture(t, "demo", "printf 'MUST NOT RUN\n'\n")
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
			var err error
			switch kind {
			case "changed":
				err = os.WriteFile(file, []byte("#!/bin/sh\nprintf 'MUST NOT RUN different\n'\n"), 0700)
			case "link":
				err = os.Symlink("/bin/sh", file)
			case "directory":
				err = os.Mkdir(file, 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			out, diagnostic, code := ownerEntryCLI(t, store.Dir(), nil, "demo", "setup")
			if code == 0 || out != "" || !strings.Contains(diagnostic, "install it again") {
				t.Fatal("drift launched", code, out, diagnostic)
			}
		})
	}
}

func TestPluginCommandEntryKeepsRootFlagsAndGlobalHelp(t *testing.T) {
	checkRealBinary(t)
	store, _ := ownerEntryFixture(t, "demo", `printf 'plugin argument=<%s>\n' "$@"
`)
	for _, args := range [][]string{{"demo", "--config", "literal"}, {"demo", "--version"}} {
		out, diagnostic, code := ownerEntryCLI(t, store.Dir(), nil, args...)
		if code != 0 || diagnostic != "" {
			t.Fatal(code, out, diagnostic)
		}
		var want strings.Builder
		for _, a := range args[1:] {
			want.WriteString("plugin argument=<" + a + ">\n")
		}
		if out != want.String() {
			t.Fatal("plugin flag treated as root flag", out, want.String())
		}
	}
	for _, args := range [][]string{{"--help"}, {"help"}, {"completion", "bash"}} {
		out, diagnostic, code := ownerEntryCLI(t, store.Dir(), nil, args...)
		if code != 0 || diagnostic != "" || out == "" || strings.Contains(out, "plugin argument=<") {
			t.Fatal(code, out, diagnostic)
		}
	}
}

func TestPluginCommandEntryPreservesSignalExit(t *testing.T) {
	checkRealBinary(t)
	store, _ := ownerEntryFixture(t, "demo", "kill -TERM $$\n")
	out, diagnostic, code := ownerEntryCLI(t, store.Dir(), nil, "demo")
	if code != 143 || out != "" || diagnostic != "" {
		t.Fatal("signal status", code, out, diagnostic)
	}
}
