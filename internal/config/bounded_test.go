package config

import (
	"strings"
	"testing"
	"time"
)

func TestBoundedSettingDefaults(t *testing.T) {
	snapshot, err := Load(fixtureInput(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	s := snapshot.Settings
	ints := [][2]int{{s.AntigravityWakesPerHour.Value, 20}, {s.LogMaxFileBytes.Value, 5 << 20}, {s.LogOldFiles.Value, 3}, {s.SendsPerPair.Value, 120}, {s.SendsPerReceiver.Value, 400}}
	for i, pair := range ints {
		if pair[0] != pair[1] {
			t.Fatalf("default %d: %d, want %d", i, pair[0], pair[1])
		}
	}
	if s.AntigravityHelperStartWait.Value != 20*time.Second || s.AntigravityHelperStartWait.Source != "default" {
		t.Fatalf("helper start wait: %+v", s.AntigravityHelperStartWait)
	}
	if s.PluginInstallTimeout.Value != 10*time.Minute || s.WatchExpireAfter.Value != 12*time.Hour || s.WatchExpireAfter.Source != "default" {
		t.Fatalf("times: %+v %+v", s.PluginInstallTimeout, s.WatchExpireAfter)
	}
}

func TestBoundedSettingsHaveASmallestAndALargestValue(t *testing.T) {
	for _, test := range []struct {
		key, group, leaf string
		good, bad        []string
	}{
		{"antigravity.wakes_per_hour", "antigravity", "wakes_per_hour", []string{`1`, `1000`}, []string{`0`, `1001`, `-1`}},
		{"antigravity.helper_start_wait", "antigravity", "helper_start_wait", []string{`"1s"`, `"10m"`}, []string{`"0"`, `"999ms"`, `"10m1s"`, `"-5s"`, `"slow"`}},
		{"logging.max_file_bytes", "logging", "max_file_bytes", []string{`65536`, `52428800`}, []string{`0`, `65535`, `52428801`}},
		{"logging.old_files", "logging", "old_files", []string{`1`, `10`}, []string{`0`, `11`}},
		{"sends.per_pair_per_hour", "sends", "per_pair_per_hour", []string{`1`, `120`, `600`}, []string{`0`, `601`}},
		{"sends.per_receiver_per_hour", "sends", "per_receiver_per_hour", []string{`1`, `400`, `600`}, []string{`0`, `601`}},
		{"plugins.install_timeout", "plugins", "install_timeout", []string{`"1m"`, `"1h"`}, []string{`"0"`, `"59s"`, `"1h1s"`, `"ten"`}},
		{"watches.expire_after", "watches", "expire_after", []string{`"1m"`, `"168h"`}, []string{`"0"`, `"59s"`, `"168h1s"`, `"-12h"`}},
	} {
		t.Run(test.key, func(t *testing.T) {
			for _, raw := range append(append([]string{}, test.good...), test.bad...) {
				input := fixtureInput(t, nil)
				path := fixtureFile(t, input, `{"`+test.group+`":{"`+test.leaf+`":`+raw+`}}`)
				_, err := Load(input)
				valid := false
				for _, good := range test.good {
					valid = valid || good == raw
				}
				if valid != (err == nil) {
					t.Fatalf("%s: %v", raw, err)
				}
				if err != nil && (!strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "Set "+test.key+" to")) {
					t.Fatalf("%s: diagnostic %v", raw, err)
				}
			}
		})
	}
}

func TestBoundedSettingsSetAndUnset(t *testing.T) {
	input := fixtureInput(t, nil)
	editValue(t, input, "antigravity.wakes_per_hour", "50")
	editValue(t, input, "logging.max_file_bytes", "65536")
	editValue(t, input, "logging.old_files", "1")
	editValue(t, input, "plugins.install_timeout", "30m")
	editValue(t, input, "sends.per_pair_per_hour", "5")
	editValue(t, input, "sends.per_receiver_per_hour", "9")
	s := editValue(t, input, "watches.expire_after", "48h").Settings
	if s.AntigravityWakesPerHour.Value != 50 || s.LogMaxFileBytes.Value != 65536 || s.LogOldFiles.Value != 1 || s.PluginInstallTimeout.Value != 30*time.Minute ||
		s.SendsPerPair.Value != 5 || s.SendsPerReceiver.Value != 9 || s.WatchExpireAfter.Value != 48*time.Hour || s.WatchExpireAfter.Source != "file" {
		t.Fatalf("%+v", s)
	}
	for _, key := range []string{"antigravity.wakes_per_hour", "logging.old_files", "sends.per_pair_per_hour"} {
		quoted := `"5"`
		if _, err := Update(input, key, &quoted); err == nil || !strings.Contains(err.Error(), "integer") {
			t.Fatalf("%s took a string: %v", key, err)
		}
		if _, err := Update(input, key, nil); err != nil {
			t.Fatal(err)
		}
	}
	over := "601"
	if _, err := Update(input, "sends.per_pair_per_hour", &over); err == nil {
		t.Fatal("a value above the maximum was written")
	}
}

func TestTheSendLimitsMayBeRaisedAndStartAtTheDefaults(t *testing.T) {
	input := fixtureInput(t, nil)
	if s := editValue(t, input, "sends.per_pair_per_hour", "600").Settings; s.SendsPerPair.Value != 600 || s.SendsPerReceiver.Value != 400 || s.SendsPerPair.Source != "file" {
		t.Fatalf("%+v", s)
	}
	if s := editValue(t, input, "sends.per_receiver_per_hour", "550").Settings; s.SendsPerPair.Value != 600 || s.SendsPerReceiver.Value != 550 {
		t.Fatalf("%+v", s)
	}
	snapshot, err := Load(fixtureInput(t, nil))
	if err != nil || snapshot.Settings.SendsPerPair.Value != 120 || snapshot.Settings.SendsPerReceiver.Value != 400 || snapshot.Settings.SendsPerPair.Source != "default" {
		t.Fatalf("no config: %+v, %v", snapshot.Settings, err)
	}
}

func TestTheHelperStartWaitIsSetAndUnset(t *testing.T) {
	input := fixtureInput(t, nil)
	s := editValue(t, input, "antigravity.helper_start_wait", "45s").Settings
	if s.AntigravityHelperStartWait.Value != 45*time.Second || s.AntigravityHelperStartWait.Source != "file" {
		t.Fatalf("%+v", s.AntigravityHelperStartWait)
	}
	quoted := `"5"`
	if _, err := Update(input, "antigravity.helper_start_wait", &quoted); err == nil {
		t.Fatal("a wait without a unit was accepted")
	}
	if _, err := Update(input, "antigravity.helper_start_wait", nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := Load(input)
	if err != nil || snapshot.Settings.AntigravityHelperStartWait.Value != 20*time.Second || snapshot.Settings.AntigravityHelperStartWait.Source != "default" {
		t.Fatalf("after unset: %+v %v", snapshot.Settings.AntigravityHelperStartWait, err)
	}
}
