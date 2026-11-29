package config

import (
	"strings"
	"testing"
)

func TestWakeLimitDefaultsAndFileValues(t *testing.T) {
	input := fixtureInput(t, nil)
	snapshot, err := Load(input)
	pair, receiver := snapshot.Settings.WakesPerPair, snapshot.Settings.WakesPerReceiver
	if err != nil || pair.Value != 20 || pair.Source != "default" || receiver.Value != 0 || receiver.Source != "default" {
		t.Fatalf("defaults: %+v %+v, %v", pair, receiver, err)
	}
	if pair.Origin != "default wakes.per_pair_per_hour" || receiver.Origin != "default wakes.per_receiver_per_hour" {
		t.Fatalf("origins: %q %q", pair.Origin, receiver.Origin)
	}
	path := fixtureFile(t, input, `{"wakes":{"per_pair_per_hour":0,"per_receiver_per_hour":1000}}`)
	snapshot, err = Load(input)
	pair, receiver = snapshot.Settings.WakesPerPair, snapshot.Settings.WakesPerReceiver
	if err != nil || pair.Value != 0 || pair.Source != "file" || receiver.Value != 1000 || pair.Origin != path+"#wakes.per_pair_per_hour" {
		t.Fatalf("file values: %+v %+v, %v", pair, receiver, err)
	}
}

func TestWakeLimitRefusesBadValues(t *testing.T) {
	for _, test := range []struct{ raw, want string }{
		{`{"wakes":{"per_pair_per_hour":-1}}`, `key "wakes.per_pair_per_hour": wake limit is out of range. Set wakes.per_pair_per_hour to an integer from 0 through 1000; 0 turns the limit off`},
		{`{"wakes":{"per_receiver_per_hour":1001}}`, `key "wakes.per_receiver_per_hour": wake limit is out of range`},
		{`{"wakes":{"per_pair_per_hour":"20"}}`, `wrong JSON type. Use an integer for this key`},
		{`{"wakes":{"per_pair_per_hour":1.5}}`, `wrong JSON type`},
		{`{"wakes":{"per_pair_per_hour":null}}`, `null is not a setting value`},
		{`{"wakes":{"per_hour":3}}`, `unknown key`},
	} {
		input := fixtureInput(t, nil)
		fixtureFile(t, input, test.raw)
		if _, err := Load(input); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", test.raw, err, test.want)
		}
	}
}

func TestWakeLimitsCanBeSetAndUnset(t *testing.T) {
	input := fixtureInput(t, nil)
	fixtureFile(t, input, `{}`)
	value := "7"
	snapshot, err := Update(input, "wakes.per_pair_per_hour", &value)
	if err != nil || snapshot.Settings.WakesPerPair.Value != 7 || snapshot.Settings.WakesPerPair.Source != "file" {
		t.Fatalf("set: %+v, %v", snapshot.Settings.WakesPerPair, err)
	}
	snapshot, err = Update(input, "wakes.per_pair_per_hour", nil)
	if err != nil || snapshot.Settings.WakesPerPair.Value != 20 || snapshot.Settings.WakesPerPair.Source != "default" {
		t.Fatalf("unset: %+v, %v", snapshot.Settings.WakesPerPair, err)
	}
	bad := "1001"
	if _, err := Update(input, "wakes.per_receiver_per_hour", &bad); err == nil {
		t.Fatal("a limit above 1000 was stored")
	}
	text := `"7"`
	if _, err := Update(input, "wakes.per_pair_per_hour", &text); err == nil {
		t.Fatal("a string was stored as a limit")
	}
}
