package config

import (
	"os"
	"strings"
	"testing"
)

func TestAntigravityIdleWakeValues(t *testing.T) {
	for _, test := range []struct {
		name, raw, source string
		want              bool
	}{
		{"missing_file", "", "default", true},
		{"empty_file", `{}`, "default", true},
		{"empty_group", `{"antigravity":{}}`, "default", true},
		{"false", `{"antigravity":{"idle_wake":false}}`, "file", false},
		{"true", `{"antigravity":{"idle_wake":true}}`, "file", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The setting is read from the config file only: no flag and no
			// environment variable can change it.
			input := fixtureInput(t, map[string]string{"ZALKI_ANTIGRAVITY_IDLE_WAKE": "false", "ZALKI_IDLE_WAKE": "false"})
			input.Flags["antigravity-idle-wake"] = "false"
			input.Flags["idle-wake"] = "false"
			if test.raw != "" {
				fixtureFile(t, input, test.raw)
			}
			snapshot, err := Load(input)
			value := snapshot.Settings.AntigravityIdleWake
			if err != nil || value.Value != test.want || value.Source != test.source {
				t.Fatalf("idle wake value/source: %+v, %v", value, err)
			}
			origin := "default antigravity.idle_wake"
			if test.source == "file" {
				origin = snapshot.Paths.ConfigFile.Value + "#antigravity.idle_wake"
			}
			if value.Origin != origin {
				t.Fatalf("idle wake origin: %q, want %q", value.Origin, origin)
			}
		})
	}
}

func TestAntigravityIdleWakeStrictness(t *testing.T) {
	for _, raw := range []string{`null`, `"false"`, `0`, `[]`, `{}`} {
		t.Run(raw, func(t *testing.T) {
			input := fixtureInput(t, nil)
			path := fixtureFile(t, input, "{\n  \"antigravity\": {\n    \"idle_wake\": "+raw+"\n  }\n}")
			_, err := Load(input)
			want := path + " line 3, key \"antigravity.idle_wake\":"
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Use true or false for this key, or remove the optional key to inherit its default") {
				t.Fatalf("strict bool repair: %v", err)
			}
		})
	}
	input := fixtureInput(t, nil)
	fixtureFile(t, input, `{"antigravity":{"wake":true}}`)
	if _, err := Load(input); err == nil || !strings.Contains(err.Error(), "Allowed keys are helper_start_wait, idle_wake, wakes_per_hour") {
		t.Fatalf("an unknown antigravity key was accepted: %v", err)
	}
}

func TestAntigravityIdleWakeSetAndUnset(t *testing.T) {
	input := fixtureInput(t, nil)
	path := fixtureFile(t, input, `{"logging":{"level":"warn"}}`)
	result := editValue(t, input, "antigravity.idle_wake", "false")
	if result.Settings.AntigravityIdleWake.Value || result.Settings.AntigravityIdleWake.Source != "file" || result.Settings.LogLevel.Value != "warn" {
		t.Fatal("set did not turn idle wake off or lost a sibling", result)
	}
	if _, err := Update(input, "antigravity.idle_wake", nil); err != nil {
		t.Fatal(err)
	}
	result, err := Load(input)
	if err != nil || !result.Settings.AntigravityIdleWake.Value || result.Settings.AntigravityIdleWake.Source != "default" {
		t.Fatal("unset did not inherit the default", result, err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "antigravity") || !strings.Contains(string(raw), "warn") {
		t.Fatal("unset left the key or lost a sibling", string(raw))
	}
	for _, value := range []string{"TRUE", "0", "null", `"false"`, "false true", "{}"} {
		if _, err := Update(input, "antigravity.idle_wake", &value); err == nil || !strings.Contains(err.Error(), "true or false") {
			t.Fatalf("value %q was accepted for a true or false key: %v", value, err)
		}
	}
}
