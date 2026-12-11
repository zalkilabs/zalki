package config

import (
	"strings"
	"testing"
	"time"
)

func TestSessionTimesDefaultsAndFileValues(t *testing.T) {
	input := fixtureInput(t, nil)
	snapshot, err := Load(input)
	busy, inactive := snapshot.Settings.BusyStaleAfter, snapshot.Settings.InactiveWarningAfter
	if err != nil || busy.Value != 30*time.Minute || busy.Source != "default" || inactive.Value != 4*time.Hour || inactive.Source != "default" {
		t.Fatalf("defaults: %+v %+v, %v", busy, inactive, err)
	}
	if busy.Origin != "default sessions.busy_stale_after" || inactive.Origin != "default sessions.inactive_warning_after" {
		t.Fatalf("origins: %q %q", busy.Origin, inactive.Origin)
	}
	path := fixtureFile(t, input, `{"sessions":{"busy_stale_after":"0s","inactive_warning_after":"90m"}}`)
	snapshot, err = Load(input)
	busy, inactive = snapshot.Settings.BusyStaleAfter, snapshot.Settings.InactiveWarningAfter
	if err != nil || busy.Value != 0 || busy.Source != "file" || inactive.Value != 90*time.Minute || busy.Origin != path+"#sessions.busy_stale_after" {
		t.Fatalf("file values: %+v %+v, %v", busy, inactive, err)
	}
}

func TestSessionTimesRefuseBadValues(t *testing.T) {
	for _, test := range []struct{ raw, want string }{
		{`{"sessions":{"busy_stale_after":"-1m"}}`, `key "sessions.busy_stale_after": invalid time. Use a nonnegative Go duration such as 30m or 4h; 0 turns it off`},
		{`{"sessions":{"inactive_warning_after":"soon"}}`, `key "sessions.inactive_warning_after": invalid time`},
		{`{"sessions":{"busy_stale_after":30}}`, `wrong JSON type`},
		{`{"sessions":{"busy_stale_after":null}}`, `null is not a setting value`},
		{`{"sessions":{"stale":"1h"}}`, `unknown key`},
	} {
		input := fixtureInput(t, nil)
		fixtureFile(t, input, test.raw)
		if _, err := Load(input); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", test.raw, err, test.want)
		}
	}
}

func TestSessionTimesCanBeSetAndUnset(t *testing.T) {
	input := fixtureInput(t, nil)
	fixtureFile(t, input, `{}`)
	value := "10m"
	snapshot, err := Update(input, "sessions.busy_stale_after", &value)
	if err != nil || snapshot.Settings.BusyStaleAfter.Value != 10*time.Minute || snapshot.Settings.BusyStaleAfter.Source != "file" {
		t.Fatalf("set: %+v, %v", snapshot.Settings.BusyStaleAfter, err)
	}
	snapshot, err = Update(input, "sessions.busy_stale_after", nil)
	if err != nil || snapshot.Settings.BusyStaleAfter.Value != 30*time.Minute || snapshot.Settings.BusyStaleAfter.Source != "default" {
		t.Fatalf("unset: %+v, %v", snapshot.Settings.BusyStaleAfter, err)
	}
	bad := "-5m"
	if _, err := Update(input, "sessions.inactive_warning_after", &bad); err == nil {
		t.Fatal("a negative time was stored")
	}
}

func TestHideIdleAfterDefaultFileAndBadValues(t *testing.T) {
	input := fixtureInput(t, nil)
	snapshot, err := Load(input)
	hide := snapshot.Settings.HideIdleAfter
	if err != nil || hide.Value != 72*time.Hour || hide.Source != "default" || hide.Origin != "default list.hide_idle_after" {
		t.Fatalf("default: %+v, %v", hide, err)
	}
	path := fixtureFile(t, input, `{"list":{"hide_idle_after":"0"}}`)
	snapshot, err = Load(input)
	hide = snapshot.Settings.HideIdleAfter
	if err != nil || hide.Value != 0 || hide.Source != "file" || hide.Origin != path+"#list.hide_idle_after" {
		t.Fatalf("file: %+v, %v", hide, err)
	}
	for _, raw := range []string{`{"list":{"hide_idle_after":"-1h"}}`, `{"list":{"hide_idle_after":"3 days"}}`} {
		fixtureFile(t, input, raw)
		if _, err := Load(input); err == nil || !strings.Contains(err.Error(), `key "list.hide_idle_after": invalid time`) {
			t.Errorf("%s: error %v", raw, err)
		}
	}
}

func TestUnconfirmedAfterDefaultFileAndBadValues(t *testing.T) {
	input := fixtureInput(t, nil)
	snapshot, err := Load(input)
	grace := snapshot.Settings.UnconfirmedAfter
	if err != nil || grace.Value != 30*time.Minute || grace.Source != "default" || grace.Origin != "default messages.unconfirmed_after" {
		t.Fatalf("default: %+v, %v", grace, err)
	}
	path := fixtureFile(t, input, `{"messages":{"unconfirmed_after":"0"}}`)
	snapshot, err = Load(input)
	grace = snapshot.Settings.UnconfirmedAfter
	if err != nil || grace.Value != 0 || grace.Source != "file" || grace.Origin != path+"#messages.unconfirmed_after" {
		t.Fatalf("file: %+v, %v", grace, err)
	}
	fixtureFile(t, input, `{"messages":{"unconfirmed_after":"2h"}}`)
	if snapshot, err = Load(input); err != nil || snapshot.Settings.UnconfirmedAfter.Value != 2*time.Hour {
		t.Fatalf("2h: %+v, %v", snapshot.Settings.UnconfirmedAfter, err)
	}
	for _, raw := range []string{`{"messages":{"unconfirmed_after":"-1h"}}`, `{"messages":{"unconfirmed_after":"soon"}}`} {
		fixtureFile(t, input, raw)
		if _, err := Load(input); err == nil || !strings.Contains(err.Error(), `key "messages.unconfirmed_after": invalid time`) {
			t.Errorf("%s: error %v", raw, err)
		}
	}
}
