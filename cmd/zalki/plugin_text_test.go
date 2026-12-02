package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

// The errors of the plugin commands that people meet most say what happened and
// the one next step, without code words. An error that is not known stays as it is.
func TestPluginFailureTextsAreFailedAndNext(t *testing.T) {
	const name = "demo"
	for _, test := range []struct {
		err  error
		want string
	}{
		{model.NewError(model.CodeConflict, "plugin already exists"), "Failed: a plugin named demo already exists.\nNext: zalki plugins show demo, or remove it first with zalki plugins remove demo."},
		{model.NewError(model.CodeConflict, "plugin already installed; remove it first"), "Failed: a plugin named demo already exists.\nNext: zalki plugins show demo, or remove it first with zalki plugins remove demo."},
		{model.NewError(model.CodeInvalidInput, "grant some access first"), "Failed: demo has no access, so it cannot be enabled.\nNext: zalki plugins grant demo --status --receive, then enable it again."},
		{model.NewError(model.CodeNotFound, "add the plugin first"), "Failed: demo is not installed.\nNext: zalki plugins list shows the installed plugins."},
		{fmt.Errorf("plugin %s is not installed", strconv.QuoteToASCII(name)), "Failed: demo is not installed.\nNext: zalki plugins list shows the installed plugins."},
		{model.NewError(model.CodeInvalidInput, "plugin name must match [a-z][a-z0-9-]{0,31}"), "Failed: \"demo\" is not a valid plugin name.\nNext: use lowercase letters, digits and hyphens, at most 32, starting with a letter."},
		{model.NewError(model.CodeInvalidInput, "plugin read invalid_input"), "Failed: Zalki could not read that message for demo.\nNext: check the session and message IDs, and that demo may read that session (zalki plugins show demo)."},
	} {
		got := pluginFailure(test.err, name)
		if errorLines(got) != test.want {
			t.Errorf("%v:\n got %q\nwant %q", test.err, errorLines(got), test.want)
		}
		if !errors.Is(got, test.err) {
			t.Errorf("%v: the cause is not reachable", test.err)
		}
		if strings.Contains(errorLines(got), "invalid_input") || strings.Contains(errorLines(got), "not_found") || strings.Contains(errorLines(got), "conflict") {
			t.Errorf("%v: the text has a code word: %q", test.err, errorLines(got))
		}
	}
	other := errors.New("some other problem")
	if got := pluginFailure(other, name); !errors.Is(got, other) || got.Error() != other.Error() {
		t.Fatalf("an unknown error was changed: %v", got)
	}
	if pluginFailure(nil, name) != nil {
		t.Fatal("no error became an error")
	}
	// A name with a control character is shown quoted, never raw.
	if got := errorLines(pluginFailure(model.NewError(model.CodeNotFound, "add the plugin first"), "a\x1bb")); strings.Contains(got, "\x1b") {
		t.Fatalf("a control character reached the text: %q", got)
	}
}

func TestPluginStatusWords(t *testing.T) {
	base := pluginStatusView{PluginFeedStatus: pluginfeed.PluginFeedStatus{Name: "demo", ID: "id", Scope: "all", Access: pluginfeed.PluginAccess{Status: true, Receive: true}}, runKnown: true, runState: pluginRunState{State: runStopped}}
	enabled := base
	enabled.Enabled = true
	mismatch := enabled
	no := false
	mismatch.PinMatches = &no
	pending := enabled
	pending.Background.OperationPending = true
	extended := base
	extended.Access = pluginfeed.PluginAccess{Status: true, Send: []string{"codex:a"}, Read: []string{"codex:a", "codex:b"}}
	extended.Scope = ""
	none := pluginStatusView{PluginFeedStatus: pluginfeed.PluginFeedStatus{Name: "demo", ID: "id"}}
	for name, test := range map[string]struct {
		value pluginStatusView
		want  string
	}{
		"disabled":                  {base, "demo: disabled.\nAccess: status and receive; scope all sessions.\nDetails: zalki plugins show demo\n"},
		"enabled and stopped":       {enabled, "demo: enabled; stopped.\nAccess: status and receive; scope all sessions.\nDetails: zalki plugins show demo\n"},
		"no access":                 {none, "demo: disabled.\nAccess: none; scope none.\nDetails: zalki plugins show demo\n"},
		"extended access":           {extended, "demo: disabled.\nAccess: status; scope none; send to 1 session; read 2 sessions.\nDetails: zalki plugins show demo\n"},
		"pin mismatch":              {mismatch, "demo: enabled; stopped.\nAccess: status and receive; scope all sessions.\n[problem] Its program changed after it was enabled.\n          Next: zalki plugins disable demo, then zalki plugins enable demo.\nDetails: zalki plugins show demo\n"},
		"login item change pending": {pending, "demo: enabled; stopped.\nAccess: status and receive; scope all sessions.\n[note] An earlier change to the background login item did not finish.\n          Next: run zalki install in your own terminal to finish it.\nDetails: zalki plugins show demo\n"},
	} {
		var out bytes.Buffer
		if err := writePluginStatusWords(&out, test.value); err != nil || out.String() != test.want {
			t.Errorf("%s:\n got %q\nwant %q (%v)", name, out.String(), test.want, err)
		}
	}
}

// status prints words, and --json prints the object. A plugin that is not
// installed exits 1 in both modes; with --json the object is still printed.
func TestPluginStatusWordsAndJSONThroughTheCommand(t *testing.T) {
	store, _ := pluginOwnerFixture(t)
	state := store.Dir()
	out, err := pluginOwnerLocal(t, state, "status", "demo")
	if err == nil || errorLines(err) != "Failed: demo is not installed.\nNext: zalki plugins list shows the installed plugins." || len(out) != 0 {
		t.Fatalf("status of a missing plugin: %q %v", out, err)
	}
	out, err = pluginOwnerLocal(t, state, "status", "demo", "--json")
	var object map[string]any
	if !errors.Is(err, errReported) || json.Unmarshal(out, &object) != nil || object["plugin"] != "demo" {
		t.Fatalf("status --json of a missing plugin: %q %v", out, err)
	}
	if out, err := pluginOwnerLocal(t, state, "add", "demo", "--exec", feedFixture(t)); err != nil {
		t.Fatal(string(out), err)
	}
	out, err = pluginOwnerLocal(t, state, "status", "demo")
	if err != nil || string(out) != "demo: disabled.\nAccess: none; scope none.\nDetails: zalki plugins show demo\n" {
		t.Fatalf("status words: %q %v", out, err)
	}
	out, err = pluginOwnerLocal(t, state, "status", "demo", "--json")
	if err != nil || json.Unmarshal(out, &object) != nil || object["plugin"] != "demo" || object["id"] == nil || object["enabled"] != false {
		t.Fatalf("status --json: %q %v", out, err)
	}
}

func TestPluginListAndShowJSON(t *testing.T) {
	store, _ := pluginOwnerFixture(t)
	state := store.Dir()
	out, err := pluginOwnerLocal(t, state, "list", "--json")
	if err != nil || strings.TrimSpace(string(out)) != "[]" {
		t.Fatalf("list --json with no plugin: %q %v", out, err)
	}
	if out, err := pluginOwnerLocal(t, state, "add", "demo", "--exec", feedFixture(t)); err != nil {
		t.Fatal(string(out), err)
	}
	var list []map[string]any
	out, err = pluginOwnerLocal(t, state, "list", "--json")
	if err != nil || json.Unmarshal(out, &list) != nil || len(list) != 1 || list[0]["plugin"] != "demo" {
		t.Fatalf("list --json: %q %v", out, err)
	}
	var show map[string]any
	out, err = pluginOwnerLocal(t, state, "show", "demo", "--json")
	if err != nil || json.Unmarshal(out, &show) != nil || show["plugin"] != "demo" || show["id"] != list[0]["id"] {
		t.Fatalf("show --json: %q %v", out, err)
	}
	if out, err := pluginOwnerLocal(t, state, "show", "nosuch", "--json"); err == nil || errorLines(err) != "Failed: nosuch is not installed.\nNext: zalki plugins list shows the installed plugins." {
		t.Fatalf("show --json of a missing plugin: %q %v", out, err)
	}
}

// Results that change nothing say so in a plain sentence, not "Done".
func TestPluginOwnerCommandsSayWhenNothingChanged(t *testing.T) {
	store, _ := pluginOwnerFixture(t)
	state := store.Dir()
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"remove", "demo"}, "Nothing to remove: demo is not installed.\n"},
		{[]string{"add", "demo", "--exec", feedFixture(t)}, "Done: added demo. It is disabled and has no access yet.\nNext: zalki plugins grant demo --status --receive, then zalki plugins enable demo.\n"},
		{[]string{"disable", "demo"}, "demo is already disabled.\n"},
		{[]string{"remove", "demo"}, "Done: removed demo.\n"},
		{[]string{"remove", "demo"}, "Nothing to remove: demo is not installed.\n"},
	} {
		out, err := pluginOwnerLocal(t, state, step.args...)
		if err != nil || string(out) != step.want {
			t.Fatalf("%v: got %q, want %q (%v)", step.args, out, step.want, err)
		}
	}
	if _, err := pluginOwnerLocal(t, state, "add", "x", "--exec", feedFixture(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginOwnerLocal(t, state, "add", "x", "--exec", feedFixture(t)); err == nil || errorLines(err) != "Failed: a plugin named x already exists.\nNext: zalki plugins show x, or remove it first with zalki plugins remove x." {
		t.Fatalf("a second add: %v", err)
	}
	if _, err := pluginOwnerLocal(t, state, "enable", "x"); err == nil || errorLines(err) != "Failed: x has no access, so it cannot be enabled.\nNext: zalki plugins grant x --status --receive, then enable it again." {
		t.Fatalf("enable without access: %v", err)
	}
	if _, err := pluginOwnerLocal(t, state, "restart", "x"); err == nil || errorLines(err) != "Failed: x is disabled, so it cannot be restarted.\nNext: zalki plugins enable x." {
		t.Fatalf("restart of a disabled plugin: %v", err)
	}
	if _, err := pluginOwnerLocal(t, state, "add", "BAD", "--exec", feedFixture(t)); err == nil || !strings.HasPrefix(errorLines(err), "Failed: \"BAD\" is not a valid plugin name.\nNext: use lowercase") {
		t.Fatalf("a bad name: %v", err)
	}
	if _, err := pluginOwnerLocal(t, state, "add", "y"); err == nil || errorLines(err) != "Failed: plugins add needs --exec with an absolute path.\nNext: zalki plugins add NAME --exec /path/to/program, or zalki plugins install FOLDER." {
		t.Fatalf("add without --exec: %v", err)
	}
}

// enable and disable say when the plugin is already in that state.
func TestPluginEnableAndDisableSayWhenNothingChanged(t *testing.T) {
	store, _ := pluginOwnerFixture(t)
	state := store.Dir()
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "demo", "--exec", feedFixture(t)}, "Done: added demo. It is disabled and has no access yet.\nNext: zalki plugins grant demo --status --receive, then zalki plugins enable demo.\n"},
		{[]string{"configure", "demo", "--scope", "all"}, "Done: demo now has scope all.\n"},
		{[]string{"grant", "demo", "--status"}, "Done: recorded the access of demo.\n"},
		{[]string{"enable", "demo"}, "Done: enabled demo.\n"},
		{[]string{"enable", "demo"}, "demo is already enabled.\n"},
		{[]string{"disable", "demo"}, "Done: disabled demo.\n"},
		{[]string{"disable", "demo"}, "demo is already disabled.\n"},
	} {
		out, err := pluginOwnerLocal(t, state, step.args...)
		if err != nil || string(out) != step.want {
			t.Fatalf("%v: got %q, want %q (%v)", step.args, out, step.want, err)
		}
	}
}
