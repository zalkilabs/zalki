package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/pluginfeed"
)

func TestDoctorActionableNotesHaveNextLines(t *testing.T) {
	for _, tt := range []struct {
		name, note, next string
		report           bool
	}{
		{"unsupported runtime", "Skipped 2 unsupported runtime records; stop the old clients.", "stop the old clients", true},
		{"unreadable sessions", "Skipped 2 unreadable or unsupported session records.", "", true},
		{"process inspection", "OS process inspection unavailable: permission denied", "", true},
		{"old login item", noteBrewUninstall, "run zalki uninstall", false},
		{"disabled login item", loginItemDisabledLine, "check System Settings > General > Login Items & Extensions > Allow in the Background", false},
		{"missing launcher", fmt.Sprintf(noteLauncherMissing, "/fixture/zalki"), "", false},
		{"notification reset", fmt.Sprintf(noteNotifyResume, "fixture", "/fixture/notifications.json"), "follow the offline reset steps above if you want to resume notifications", false},
		{"invalid notification state", noteNotifyInvalid, "", false},
		{"unfinished notification", noteNotifyUnfinished, "", false},
		{"unreadable inbox", "the inbox list of plugin demo is in \"/fixture/inbox.json\" and Zalki cannot read it. It is Zalki's file: if you remove it, messages that are still waiting for the plugin will not be offered", "", false},
		{"damaged old inbox", "plugin demo has a file named inbox.json in its data folder, \"/fixture/inbox.json\". It looks like a Zalki inbox list but cannot be used, so it is left in place and the messages in it are not offered. If it is not yours to keep, move it out of the data folder", "if it is not yours to keep, move it out of the data folder", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			facts := healthyFacts()
			if tt.report {
				facts.report.Notes = append(facts.report.Notes, tt.note)
			} else {
				facts.background.Notes = []string{tt.note}
			}
			got := findCheck(t, coreChecks(facts), tt.note)
			want := doctorCheck{Name: tt.note, Status: checkNote, Fix: tt.next}
			if got != want {
				t.Fatalf("doctor note = %+v, want %+v", got, want)
			}
		})
	}
}

func TestDoctorCLIShowsNextForActingNotes(t *testing.T) {
	binary := checkRealBinary(t)
	home := t.TempDir()
	store, err := bus.NewStore(filepath.Join(home, "state"), adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	feed := pluginfeed.NewPluginFeed(store, "demo")
	if err := feed.AddExternalPlugin(binary, nil); err != nil {
		t.Fatal(err)
	}
	runtimeID := model.NewUUID()
	runtimePath := filepath.Join(store.Dir(), "runtimes", runtimeID+".json")
	if err := os.MkdirAll(filepath.Dir(runtimePath), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		runtimePath:             fmt.Sprintf(`{"id":%q}`, runtimeID),
		notifyPath(store.Dir()): `{}`,
		filepath.Join(store.Dir(), "plugins", "demo.data", "inbox.json"): `{"version":1,"installation":"` + model.NewUUID() + `","entries":[],"quota":{}}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	args := []string{"doctor", "--state", store.Dir(), "--log-level", "off"}
	output, stderr, code := runInstalledBinary(t, binary, home, args...)
	if code != 0 {
		t.Fatalf("doctor exited %d: %s\n%s", code, stderr, output)
	}
	raw, stderr, code := runInstalledBinary(t, binary, home, append(args, "--json")...)
	if code != 0 {
		t.Fatalf("doctor --json exited %d: %s\n%s", code, stderr, raw)
	}
	var report struct {
		Checks     []doctorCheck        `json:"checks"`
		Notes      []string             `json:"notes"`
		Background doctorBackgroundView `json:"plugins_background"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	notes := slices.Concat(report.Notes, report.Background.Notes)
	for marker, next := range map[string]string{
		"Skipped 1 unsupported runtime records":       "stop the old clients",
		"To resume notifications, reset them offline": "follow the offline reset steps above if you want to resume notifications",
		"looks like a Zalki inbox list":               "if it is not yours to keep, move it out of the data folder",
	} {
		check := findCheck(t, report.Checks, marker)
		want := doctorCheck{Name: check.Name, Status: checkNote, Fix: next}
		if check != want || !slices.Contains(notes, check.Name) ||
			!strings.Contains(output, check.Name+"\n          Next: "+next+"\n") {
			t.Errorf("doctor did not show Next for %q: %+v\n%s", marker, check, output)
		}
	}
	if check := findCheck(t, report.Checks, noteNotifyInvalid); check.Fix != "" ||
		strings.Contains(output, check.Name+"\n          Next: ") {
		t.Errorf("the notification status itself gave instructions: %+v\n%s", check, output)
	}
}
