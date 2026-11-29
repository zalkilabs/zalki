package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestConfigWakesShowSourcesAndRange(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, ".config", "zalki", "config.json")
	writeConfigFixture(t, path, `{"wakes":{"per_pair_per_hour":5,"per_receiver_per_hour":0}}`)
	out, diagnostic, err := execute(t, home, "", "config", "show", "--json")
	var show configShowOutput
	if err != nil || diagnostic != "" || json.Unmarshal([]byte(out), &show) != nil {
		t.Fatalf("show: err=%v diagnostic=%q", err, diagnostic)
	}
	pair, receiver := show.Settings.Wakes.PerPairPerHour, show.Settings.Wakes.PerReceiverPerHour
	if pair.Value != 5 || pair.Source != "file" || receiver.Value != 0 || receiver.Source != "file" || pair.Origin != path+"#wakes.per_pair_per_hour" {
		t.Fatalf("pair %+v, receiver %+v", pair, receiver)
	}
}

func TestConfigWakesSetUnsetAndRange(t *testing.T) {
	home := configTestHome(t)
	writeConfigFixture(t, filepath.Join(home, ".config", "zalki", "config.json"), `{"wakes":{"per_pair_per_hour":5}}`)
	out, _, err := execute(t, home, "", "config", "set", "wakes.per_receiver_per_hour", "12")
	if err != nil || !strings.HasPrefix(out, "Done: wakes.per_receiver_per_hour is now 12 (config file).\n") {
		t.Fatalf("set: %s %v", out, err)
	}
	_, _, err = execute(t, home, "", "config", "set", "wakes.per_pair_per_hour", "1001")
	want := "Failed: wakes.per_pair_per_hour was not changed: wake limit is out of range.\nNext: set wakes.per_pair_per_hour to an integer from 0 through 1000; 0 turns the limit off."
	if err == nil || errorLines(err) != want {
		t.Fatalf("a limit above 1000: %v", err)
	}
	out, _, err = execute(t, home, "", "config", "unset", "wakes.per_pair_per_hour")
	if err != nil || !strings.HasPrefix(out, "Done: wakes.per_pair_per_hour is back to its default, 20.") {
		t.Fatalf("unset: %s %v", out, err)
	}
}

func TestWakeLimitsOfTheSnapshotReachTheStore(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "settings.json")
	writeConfigFixture(t, path, `{"codex":{"allow_queue_fallback":true},"wakes":{"per_pair_per_hour":1}}`)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	service, err := codexOptionsFixture(t, home, path).service()
	if err != nil {
		t.Fatal(err)
	}
	sender, key, err := service.Store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	target, _, err := service.Store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	notes := make([]string, 0, 2)
	for range 2 {
		msg, err := service.Send(context.Background(), bus.SendRequest{Actor: sender.ID, Capability: key, To: target.ID, Body: "ping", MessageID: model.NewUUID()})
		if err != nil {
			t.Fatal(err)
		}
		notes = append(notes, msg.WakeNote)
	}
	if notes[0] != "" || !strings.HasPrefix(notes[1], "Delivered, but you have woken this chat once in the last hour (the limit is 1).") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestDoctorShowsTheWakeLimits(t *testing.T) {
	for _, test := range []struct {
		pair, receiver int
		want           string
	}{
		{20, 40, "Wake limits: 20 per hour from one sender, 40 per hour from all senders"},
		{0, 40, "Wake limits: no limit from one sender, 40 per hour from all senders"},
		{20, 0, "Wake limits: 20 per hour from one sender, no limit from all senders"},
		{0, 0, "Wake limits: off"},
	} {
		if got := wakeLimitCheck(test.pair, test.receiver); got.Name != test.want || got.Status != checkOK {
			t.Errorf("%d/%d: %+v, want %q", test.pair, test.receiver, got, test.want)
		}
	}
}

// The help of config set says which wake limit is on by default and which is off.
func TestConfigSetHelpNamesTheWakeDefaults(t *testing.T) {
	out, _, err := execute(t, configTestHome(t), "", "config", "set", "--help")
	flat := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"wakes.per_pair_per_hour (default 20) is on by default",
		"wakes.per_receiver_per_hour (default 0) is off by default and is meant for a user who wants to protect one busy chat",
		"0 turns a limit off",
	} {
		if err != nil || !strings.Contains(flat, want) {
			t.Errorf("config set help lacks %q (err %v):\n%s", want, err, out)
		}
	}
}

// The doctor command itself, not only its check function, shows the wake limits
// from the settings: the number from the file, and "no limit" for the default of 0.
func TestDoctorCommandShowsTheConfiguredWakeLimits(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, "c.json")
	writeConfigFixture(t, path, `{"wakes":{"per_pair_per_hour":7}}`)
	out, _, _ := execute(t, home, "", "--config", path, "doctor", "--json")
	var report struct {
		Checks []struct {
			Name string `json:"name"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("doctor --json is not JSON: %v\\n%s", err, out)
	}
	const want = "Wake limits: 7 per hour from one sender, no limit from all senders"
	for _, check := range report.Checks {
		if check.Name == want {
			return
		}
	}
	t.Fatalf("doctor lists no %q: %+v", want, report.Checks)
}
