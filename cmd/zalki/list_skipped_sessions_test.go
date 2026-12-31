package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
)

// skippedListFixture is a state folder with one healthy session and one record
// that a newer zalki wrote (schema 99), which this build skips.
func skippedListFixture(t *testing.T) (home, state, healthyID, futureID, path string, raw []byte) {
	t.Helper()
	for _, key := range []string{"CODEX_HOME", "CURSOR_CONFIG_DIR", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, t.TempDir())
	}
	home = t.TempDir()
	state = filepath.Join(home, "state")
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	healthy, _, err := store.Register("cursor", "00000000-0000-4000-8000-000000000061", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	future, _, err := store.Register("cursor", "00000000-0000-4000-8000-000000000062", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(state, "sessions", strings.ReplaceAll(future.ID, ":", "_")+".json")
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["schema"] = json.RawMessage(`99`)
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return home, state, healthy.ID, future.ID, path, raw
}

func TestListKeepsHealthySessionsAndWarnsOnceForSkippedRecords(t *testing.T) {
	home, state, healthyID, futureID, path, raw := skippedListFixture(t)
	output, warning, err := execute(t, home, "", "list", "--json", "--state", state)
	if err != nil || !strings.Contains(output, healthyID) || strings.Contains(output, futureID) || !strings.Contains(warning, "1 session record cannot be read, so it is not listed.\nNext: run zalki doctor") || strings.Count(warning, "\n") != 2 {
		t.Fatal("list lost output or warning", output, warning, err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(raw, after) {
		t.Fatal("list changed skipped record")
	}
}

// list --complete prints everything as usual and only changes the exit status:
// 3 when a record was skipped, 0 when the list is complete.
func TestListCompleteExitsWithStatus3WhenARecordWasSkipped(t *testing.T) {
	home, state, healthyID, futureID, path, raw := skippedListFixture(t)
	for _, args := range [][]string{{"list", "--json", "--complete", "--state", state}, {"list", "--complete", "--state", state}} {
		output, warning, err := execute(t, home, "", args...)
		if err != errListIncomplete || commandExitCode(err) != exitListIncomplete { //nolint:errorlint // The exit status is chosen by identity.
			t.Fatalf("%v: error %v, exit %d", args, err, commandExitCode(err))
		}
		if !strings.Contains(output, healthyID) || strings.Contains(output, futureID) || !strings.Contains(warning, "1 session record cannot be read, so it is not listed.\nNext: run zalki doctor") {
			t.Fatalf("%v: output %q, warning %q", args, output, warning)
		}
		if strings.Contains(warning, "incomplete") || strings.Contains(output, "incomplete") {
			t.Fatalf("%v: the exit status needs no extra text: %q %q", args, output, warning)
		}
	}
	output, _, _ := execute(t, home, "", "list", "--json", "--complete", "--state", state)
	var rows []map[string]any
	if err := json.Unmarshal([]byte(output), &rows); err != nil || len(rows) != 1 || rows[0]["id"] != healthyID {
		t.Fatalf("the JSON is still the plain array: %v %q", err, output)
	}
	// Without the flag nothing changes: exit 0, the same note.
	if _, warning, err := execute(t, home, "", "list", "--json", "--state", state); err != nil || !strings.Contains(warning, "cannot be read") {
		t.Fatalf("no flag: %v %q", err, warning)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(raw, after) {
		t.Fatal("list changed the skipped record")
	}
}

func TestListCompleteWithAWholeListIsQuietAndExitsZero(t *testing.T) {
	home, state, healthyID, futureID, path, _ := skippedListFixture(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	output, warning, err := execute(t, home, "", "list", "--json", "--complete", "--state", state)
	if err != nil || warning != "" || !strings.Contains(output, healthyID) || strings.Contains(output, futureID) {
		t.Fatalf("%v %q %q", err, output, warning)
	}
}

func TestListCompleteIsInTheHelpAndAnErrorStaysStatus1(t *testing.T) {
	out, _, err := execute(t, t.TempDir(), "", "list", "--help")
	if err != nil || !strings.Contains(out, "--complete") || !strings.Contains(out, "exit with status 3") {
		t.Fatalf("%v %q", err, out)
	}
	fake := &fakeDiagnostics{listErr: errors.New("boom"), skipped: 2}
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if _, err := listSessions(cmd, fake, true, false, false); err == nil || errors.Is(err, errListIncomplete) || commandExitCode(err) != 1 {
		t.Fatalf("a failed read is an ordinary error: %v", err)
	}
}

// A failure after the records were counted stays that failure (status 1); it is
// not turned into "incomplete".
func TestListResultKeepsAFailureAndOnlyCompleteMakesItIncomplete(t *testing.T) {
	boom := errors.New("journal broken")
	for _, tc := range []struct {
		skipped  int
		err      error
		complete bool
		want     error
	}{
		{0, nil, true, nil},
		{2, nil, false, nil},
		{2, nil, true, errListIncomplete},
		{1, nil, true, errListIncomplete},
		{2, boom, true, boom},
		{2, boom, false, boom},
		{0, boom, true, boom},
	} {
		if got := listResult(tc.skipped, tc.err, tc.complete); got != tc.want { //nolint:errorlint // Identity on purpose: a wrapped value would exit 1.
			t.Errorf("%+v: got %v", tc, got)
		}
	}
}

// Programs that read the list (a plugin that needs to know if a client can be woken)
// rely on receive.idle_wake in each row: for Cursor it is true only when the session
// records a listener (the list does not check that its helper still runs), and the
// list shows no listener itself.
func TestListJSONReceiveIdleWakeFollowsTheListenerAndShowsNoListener(t *testing.T) {
	home, state, _, _, path, _ := skippedListFixture(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	store := bus.StoreAt(state, bus.WithRegistry(adapters.Builtin()))
	armed, _, err := store.Register("cursor", "00000000-0000-4000-8000-000000000063", "/fixture", nil)
	if err != nil {
		t.Fatal(err)
	}
	armedPath := filepath.Join(state, "sessions", strings.ReplaceAll(armed.ID, ":", "_")+".json")
	raw, err := os.ReadFile(armedPath)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["listener"] = map[string]any{"id": "11111111-1111-4111-8111-111111111111", "generation": armed.Generation}
	raw, _ = json.Marshal(record)
	if err := os.WriteFile(armedPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	output, _, err := execute(t, home, "", "list", "--json", "--state", state)
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID      string `json:"id"`
		Receive struct {
			IdleWake         bool `json:"idle_wake"`
			RequiresListener bool `json:"requires_listener"`
		} `json:"receive"`
	}
	if err := json.Unmarshal([]byte(output), &rows); err != nil || len(rows) != 2 {
		t.Fatalf("%v %q", err, output)
	}
	for _, row := range rows {
		if !row.Receive.RequiresListener || row.Receive.IdleWake != (row.ID == armed.ID) {
			t.Errorf("%s: requires_listener=%v idle_wake=%v", row.ID, row.Receive.RequiresListener, row.Receive.IdleWake)
		}
	}
	if strings.Contains(output, `"listener"`) {
		t.Fatalf("the list shows a listener: %s", output)
	}
}

// A sessions folder that cannot be read is an error under --complete: not status 0
// with an empty list, and not status 3 (no record was skipped; the list is unknown).
func TestListCompleteWithAnUnreadableSessionsFolderFailsWithStatus1(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a folder mode does not stop root")
	}
	home, state, _, _, _, _ := skippedListFixture(t)
	dir := filepath.Join(state, "sessions")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	output, _, err := execute(t, home, "", "list", "--json", "--all", "--complete", "--state", state)
	if err == nil || commandExitCode(err) != 1 || strings.Contains(output, "[") {
		t.Fatalf("exit %d, err %v, output %q", commandExitCode(err), err, output)
	}
}
