//go:build darwin || linux

package main

import (
	"strings"
	"testing"
	"time"
)

func TestPluginInstallRealTerminalShowsDistinctAccessTargets(t *testing.T) {
	binary := checkRealBinary(t)
	store, send := pluginOwnerFixture(t)
	read, _, err := store.Register("codex", "00000000-0000-4000-8000-000000000002", t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.NewReplacer(`"send":false`, `"send":true`, `"read":false`, `"read":true`).Replace(nativeInstallManifest)
	folder := writeInstallFolder(t, manifest, map[string]string{"bin/plugin": "#!/bin/sh\nexit 0\n"})

	session := startPTYInstall(t, binary, store.Dir(), folder, "xterm-256color")
	deadline := time.After(20 * time.Second)
	session.answer(t, deadline,
		[2]string{"SEND targets (", "@" + send.ID + "\n"},
		[2]string{"READ targets (", "@" + read.ID + "\n"},
	)
	session.waitFor(t, "Install it? [y/N] ", deadline)

	want := "  SEND messages on its own to: \"\" (@" + send.ID + ")\n" +
		"  READ the messages of: \"\" (@" + read.ID + ")\n"
	screen := strings.ReplaceAll(session.output(), "\r\n", "\n")
	if !strings.Contains(screen, want) {
		t.Fatalf("install review assigned the wrong targets:\nwant %s\nscreen:\n%s", want, screen)
	}
	session.typeText(t, "n")
	session.assertExitThenShellGetsInput(t, "0")
	assertNothingInstalled(t, store.Dir())
}

func TestPluginUpdateRealTerminalTogglesStatus(t *testing.T) {
	binary := checkRealBinary(t)
	state, folder, old := installedUpdateFolder(t, "demo")
	changeUpdateFolder(t, folder)

	session := startPTYUpdate(t, binary, state, "xterm-256color")
	deadline := time.After(20 * time.Second)
	session.answer(t, deadline, [2]string{"Update with these choices?", "sn"})
	session.waitFor(t, "Cancelled. The old version is still installed.", deadline)

	screen := strings.ReplaceAll(session.output(), "\r\n", "\n")
	_, after, found := strings.Cut(screen, "\nSTATUS: true -> true (scope all sessions, now and later)\n")
	if !found || !strings.Contains(after, "\nSTATUS: true -> false (scope all sessions, now and later)\n") {
		t.Fatalf("raw s did not toggle the STATUS row:\n%s", screen)
	}
	if got := readInstallStatus(t, state, "demo"); got.Revision != old.Revision || !got.Access.Status || !got.Access.Receive {
		t.Fatal("cancelling the review changed the installed status or receive access")
	}
}
