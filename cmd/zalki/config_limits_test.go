package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestConfigShowListsTheAntigravityLimitAfterTheWakeLimits(t *testing.T) {
	home := configTestHome(t)
	out, _, err := execute(t, home, "", "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	wakes, agy := strings.Index(out, "wakes.per_receiver_per_hour"), strings.Index(out, "antigravity.wakes_per_hour")
	if wakes < 0 || agy < wakes {
		t.Fatalf("order: %s", out)
	}
	for _, key := range []string{"sends.per_pair_per_hour", "sends.per_receiver_per_hour", "watches.expire_after", "logging.max_file_bytes", "logging.old_files", "plugins.install_timeout"} {
		if !strings.Contains(out, key) {
			t.Fatalf("%s is missing: %s", key, out)
		}
	}
}

// limitOptions are the options of one command run with the given config file.
func limitOptions(t *testing.T, contents string) *commandOptions {
	t.Helper()
	home := configTestHome(t)
	writeConfigFixture(t, filepath.Join(home, ".config", "zalki", "config.json"), contents)
	opts := newCommandOptions(home)
	opts.root = newRootCommand(home)
	opts.root.SetOut(io.Discard)
	opts.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return opts
}

func TestACommandAppliesTheSendLimitAndTheWatchTimeOfTheConfigFile(t *testing.T) {
	opts := limitOptions(t, `{"sends":{"per_pair_per_hour":1},"watches":{"expire_after":"48h"}}`)
	service, err := opts.service()
	if err != nil {
		t.Fatal(err)
	}
	sender, key, err := service.Store.Register("codex", "00000000-0000-4000-8000-0000000000c1", "/w", nil)
	if err != nil {
		t.Fatal(err)
	}
	target, _, err := service.Store.Register("codex", "00000000-0000-4000-8000-0000000000c2", "/w", nil)
	if err != nil {
		t.Fatal(err)
	}
	service.Deliver = func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusSubmitted)
	}
	send := func() error {
		_, err := service.Send(t.Context(), bus.SendRequest{Actor: sender.ID, Capability: key, To: target.ID, Body: "hello"})
		return err
	}
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if err := send(); model.ErrorCodeOf(err) != model.CodeRateLimited || !strings.Contains(err.Error(), "pair hourly cap (1/hour, sends.per_pair_per_hour)") {
		t.Fatal("the second message passed a limit of one, or the refusal does not name the setting", err)
	}
	before := time.Now()
	watch, err := service.Watch(sender.ID, key, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	if expires, err := time.Parse(time.RFC3339Nano, watch.ExpiresAt); err != nil || expires.Before(before.Add(48*time.Hour)) {
		t.Fatalf("watch expires %q, %v", watch.ExpiresAt, err)
	}
}

func TestTheLogAndBuildSettingsComeFromTheConfigFile(t *testing.T) {
	opts := limitOptions(t, `{"logging":{"max_file_bytes":70000,"old_files":7},"plugins":{"install_timeout":"30m"}}`)
	// A dry run asks for the build time before anything loaded the settings.
	if got := opts.pluginBuildTimeout(); got != 30*time.Minute {
		t.Fatalf("timeout before the settings were loaded: %s", got)
	}
	if err := opts.loadConfig(); err != nil {
		t.Fatal(err)
	}
	if got := opts.pluginBuildTimeout(); got != 30*time.Minute {
		t.Fatalf("timeout: %s", got)
	}
	cfg, err := opts.loggerConfig(opts.snapshot.Paths)
	if err != nil || cfg.MaxFileBytes != 70000 || cfg.OldFiles != 7 {
		t.Fatalf("log settings: %+v, %v", cfg, err)
	}
}

func TestBinaryAgyListenKeepsTheSetWakeLimit(t *testing.T) {
	w := newAgyWorld(t)
	writeConfigFixture(t, w.config, `{"antigravity":{"wakes_per_hour":1}}`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	exe := copyAsAgy(t)
	address := filepath.Join(t.TempDir(), "ls")
	a := chatUnder(ctx, t, w, exe)
	if started := w.start(t, a, w.shellEnv(a, address, agyToken)); started.Code != 0 {
		t.Fatalf("start: %+v", started)
	}
	send := newAgySender(ctx, t, w)
	send("first")
	agyWaitFor(t, "the first wake", 15*time.Second, func() bool { return wakeCallsOf(t, address) == 1 })
	w.turn(t, a, agyTestChat)
	time.Sleep(5500 * time.Millisecond) // past the window in which wakes merge
	send("second")
	time.Sleep(2 * time.Second)
	if got := wakeCallsOf(t, address); got != 1 {
		t.Fatalf("%d wakes with a limit of one", got)
	}
	a.stop(t)
}
