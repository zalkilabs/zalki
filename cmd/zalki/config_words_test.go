package main

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/config"
)

// words runs a command with --config set to path and returns stdout, stderr and
// the lines of a failure.
func words(t *testing.T, home, path string, args ...string) (out, diagnostic, failed string) {
	t.Helper()
	out, diagnostic, err := execute(t, home, "", append([]string{"--config", path}, args...)...)
	if err != nil {
		failed = errorLines(err)
	}
	return out, diagnostic, failed
}

func TestConfigShowSaysWhereEachValueComesFrom(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	state := filepath.Join(home, ".local", "state", "zalki")
	out, diagnostic, failed := words(t, home, path, "config", "show")
	if diagnostic != "" || failed != "" {
		t.Fatalf("show: %q %q", diagnostic, failed)
	}
	for _, want := range []string{
		"Config file: " + path + " (flag --config, not created yet)\n",
		"State folder: " + state + " (default)\n",
		"codex.allow_queue_fallback",
		"logging.file                     " + filepath.Join(state, "logs", "zalki.jsonl") + "  default, inside the state folder\n",
		"sessions.busy_stale_after        30m0s",
		"\nChange one with: zalki config set KEY VALUE\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show output lacks %q:\n%s", want, out)
		}
	}
	writeConfigFixture(t, path, `{"logging":{"level":"debug"},"messages":{"max_body_bytes":2048}}`)
	t.Setenv("ZALKI_LOG_FILE", "-")
	out, _, _ = words(t, home, path, "--log-level", "warn", "config", "show")
	for _, want := range []string{"messages.max_body_bytes          2048", "  config file\n", "warn", "flag --log-level\n", "environment ZALKI_LOG_FILE\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("sources: output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "(flag --config, not created yet)") {
		t.Errorf("an existing file is called not created:\n%s", out)
	}
}

// The words list every setting that --json lists: a new setting cannot be left out.
func TestConfigShowWordsListEverySettingOfTheJSON(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	jsonOut, _, _ := words(t, home, path, "config", "show", "--json")
	var shown struct {
		Settings map[string]map[string]json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &shown); err != nil {
		t.Fatal(err)
	}
	var want []string
	for group, keys := range shown.Settings {
		for key, raw := range keys {
			var value struct {
				Source *string `json:"source"`
			}
			if json.Unmarshal(raw, &value) == nil && value.Source != nil {
				want = append(want, group+"."+key)
			}
		}
	}
	var got []string
	out, _, _ := words(t, home, path, "config", "show")
	for line := range strings.SplitSeq(out, "\n") {
		if key, _, found := strings.Cut(line, " "); found && strings.Contains(key, ".") && !strings.HasPrefix(line, "Config") && !strings.HasPrefix(line, "State") {
			got = append(got, key)
		}
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("words list %v, JSON lists %v", got, want)
	}
}

func TestConfigShowWarnsWhenQueueFallbackIsOn(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	writeConfigFixture(t, path, `{"codex":{"allow_queue_fallback":true}}`)
	out, diagnostic, _ := words(t, home, path, "config", "show")
	if !strings.Contains(out, "codex.allow_queue_fallback       true") || !strings.HasPrefix(diagnostic, "[note] Queue fallback is on: Enabling queue fallback passes the full message envelope") {
		t.Fatalf("show:\n%s\nstderr %q", out, diagnostic)
	}
}

func TestConfigSetAndUnsetWords(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	next := "Next: restart or reconnect running clients so they use it.\n"
	for _, step := range []struct {
		args      []string
		out, diag string
	}{
		{[]string{"config", "set", "logging.level", "info"}, "Done: logging.level is now info (config file).\n" + next, ""},
		{[]string{"config", "set", "logging.level", "info"}, "logging.level is already info. Nothing changed.\n", ""},
		{[]string{"config", "set", "logging.level", "debug"}, "Done: logging.level is now debug (config file).\n" + next, ""},
		{[]string{"config", "set", "logging.level", "debug"}, "logging.level is already debug. Nothing changed.\n", ""},
		{[]string{"--log-level", "warn", "config", "set", "logging.level", "error"}, "Done: logging.level is error in the config file, but --log-level sets warn for this command.\n" + next, ""},
		{[]string{"--log-level", "warn", "config", "unset", "logging.level"}, "Done: logging.level is unset in the config file. --log-level still sets it to warn for this command.\n" + next, ""},
		{[]string{"config", "set", "logging.level", "debug"}, "Done: logging.level is now debug (config file).\n" + next, ""},
		{[]string{"config", "unset", "logging.level"}, "Done: logging.level is back to its default, info.\n" + next, ""},
		{[]string{"config", "unset", "logging.level"}, "logging.level has no setting in the config file. Nothing changed.\n", ""},
		{[]string{"config", "set", "codex.allow_queue_fallback", "true"}, "Done: codex.allow_queue_fallback is now true (config file).\n" + next, "[note] Queue fallback is on: " + codexQueueFallbackExposure + "\n"},
	} {
		out, diagnostic, failed := words(t, home, path, step.args...)
		if out != step.out || diagnostic != step.diag || failed != "" {
			t.Errorf("%v:\nstdout %q\nstderr %q\nfailure %q\nwant %q %q", step.args, out, diagnostic, failed, step.out, step.diag)
		}
	}
	// --json keeps the one-line object.
	out, _, _ := words(t, home, path, "config", "set", "logging.level", "warn", "--json")
	if !strings.HasPrefix(out, `{"key":"logging.level","value":"warn","source":"file","origin":`) {
		t.Fatalf("set --json: %q", out)
	}
}

func TestConfigFailuresUseTheCommonLines(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "set", "logging.level", "loud"}, "Failed: logging.level was not changed: invalid log level.\nNext: use debug, info, warn, error, or off."},
		{[]string{"config", "set", "messages.max_body_bytes", "x"}, "Failed: messages.max_body_bytes was not changed: invalid value.\nNext: use an integer for this key, or remove the optional key to inherit its default."},
		{[]string{"config", "set", "list.hide_idle_after", "soon"}, "Failed: list.hide_idle_after was not changed: invalid time.\nNext: use a nonnegative Go duration such as 30m or 4h; 0 turns it off."},
	} {
		if _, diagnostic, failed := words(t, home, path, test.args...); failed != test.want || diagnostic != "" {
			t.Errorf("%v: %q (stderr %q), want %q", test.args, failed, diagnostic, test.want)
		}
	}
	writeConfigFixture(t, path, "{\n  \"logging\": {\n")
	broken := "Failed: the config file cannot be read: incomplete JSON object at line 3.\nNext: fix " + path + ", then run the command again."
	for _, args := range [][]string{{"config", "show"}, {"config", "set", "logging.level", "debug"}} {
		out, _, err := execute(t, home, "", append([]string{"--config", path}, args...)...)
		if out != "" || errorLines(err) != broken {
			t.Errorf("%v: %q, want %q", args, errorLines(err), broken)
		}
		if cause := errors.Unwrap(err); cause == nil || cause.Error() != path+" line 3: incomplete JSON object. Correct the JSON syntax at this line" {
			t.Errorf("%v: the cause behind the words is %v", args, cause)
		}
	}
	writeConfigFixture(t, path, `{"logging":{"level":"loud"}}`)
	if _, _, failed := words(t, home, path, "config", "show"); failed != "Failed: the setting logging.level cannot be used: invalid log level.\nNext: use debug, info, warn, error, or off." {
		t.Errorf("a bad value in the file: %q", failed)
	}
	// A bad value from the environment is a setting problem too, with its own origin in the text.
	writeConfigFixture(t, path, `{}`)
	t.Setenv("ZALKI_LOG_LEVEL", "loud")
	_, _, err := execute(t, home, "", "--config", path, "config", "show")
	var setting *config.SettingError
	const text = "ZALKI_LOG_LEVEL, key logging.level: invalid log level. Use debug, info, warn, error, or off"
	if !errors.As(err, &setting) || setting.Key != "logging.level" || setting.File != "" || setting.Line != 0 || errors.Unwrap(err).Error() != text {
		t.Errorf("a bad environment value: %+v / %v", setting, err)
	}
}

// The error behind the words is still the exact text that scripts saw before.
func TestSettingErrorKeepsItsText(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	writeConfigFixture(t, path, "{\n  \"logging\": {\n    \"level\": \"loud\"\n  }\n}\n")
	_, _, err := execute(t, home, "", "--config", path, "config", "show")
	var setting *config.SettingError
	if !errors.As(err, &setting) || setting.Key != "logging.level" || setting.Line != 3 || setting.File != path {
		t.Fatalf("setting error %+v from %v", setting, err)
	}
	want := path + ` line 3, key "logging.level": invalid log level. Use debug, info, warn, error, or off`
	if setting.Error() != want || errors.Unwrap(err).Error() != want {
		t.Fatalf("text %q, want %q", setting.Error(), want)
	}
}
