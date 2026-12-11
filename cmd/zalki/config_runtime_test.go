package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestConfigRuntimeLogging(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, ".config", "zalki", "config.json")
	log := filepath.Join(filepath.Dir(path), "configured.jsonl")
	writeConfigFixture(t, path, `{"logging":{"level":"debug","file":"configured.jsonl"}}`)
	if _, diagnostic, err := execute(t, home, "", "version"); err != nil || diagnostic != "" {
		t.Fatal("file logging failed", err, diagnostic)
	}
	before, err := os.ReadFile(log)
	if err != nil || !bytes.Contains(before, []byte(`"msg":"command.completed"`)) {
		t.Fatal("file level/path did not configure runtime logging", err)
	}
	if _, diagnostic, err := execute(t, home, "", "version", "--log-level", "off"); err != nil || diagnostic != "" {
		t.Fatal("logging flag override failed", err, diagnostic)
	}
	after, err := os.ReadFile(log)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("off flag did not suppress file logging", err)
	}
	_, diagnostic, err := execute(t, home, "", "version", "--log-file", "-")
	if err != nil || !strings.Contains(diagnostic, `"msg":"command.completed"`) {
		t.Fatal("stderr flag did not override the configured file", err, diagnostic)
	}
	writeConfigFixture(t, path, `{"logging":{"level":"off","file":"configured.jsonl"}}`)
	if _, diagnostic, err := execute(t, home, "", "version"); err != nil || diagnostic != "" {
		t.Fatal("file off level failed", err, diagnostic)
	}
	after, err = os.ReadFile(log)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("file off level still wrote events", err)
	}
}

func TestConfigLogFileCannotOverwriteSelectedConfig(t *testing.T) {
	for _, alias := range []string{"direct", "hardlink", "symlink", "missing"} {
		t.Run(alias, func(t *testing.T) {
			home := configTestHome(t)
			configFile := filepath.Join(home, "config.json")
			if alias != "missing" {
				writeConfigFixture(t, configFile, `{}`)
			}
			logFile := configFile
			if alias == "hardlink" || alias == "symlink" {
				logFile = filepath.Join(home, "log-alias")
				link := os.Link
				if alias == "symlink" {
					link = os.Symlink
				}
				if err := link(configFile, logFile); err != nil {
					t.Fatal(err)
				}
			}
			before := cliSnapshot(t, home)
			out, diagnostic, err := execute(t, home, "", "--config", configFile, "--log-level=debug", "--log-file", logFile, "version")
			if err == nil || out != "" || diagnostic != "" || !strings.Contains(err.Error(), "--log-file points at the selected config file") || !reflect.DeepEqual(before, cliSnapshot(t, home)) {
				t.Fatal("diagnostic sink could overwrite the selected settings file", err)
			}
		})
	}
}

func TestConfigRuntimeLazyLogging(t *testing.T) {
	for _, raw := range []string{`{"logging":{"level":"debug"}}`, `{"logging":{"level":"debug","file":""}}`} {
		t.Run(raw, func(t *testing.T) {
			home := configTestHome(t)
			path := filepath.Join(home, ".config", "zalki", "config.json")
			writeConfigFixture(t, path, raw)
			if _, diagnostic, err := execute(t, home, "", "version"); err != nil || diagnostic != "" {
				t.Fatal(err, diagnostic)
			}
			if _, err := os.Stat(filepath.Join(home, ".local")); !os.IsNotExist(err) {
				t.Fatal("derived default sink created state before the journal", err)
			}
			explicit := filepath.Join(home, ".local", "state", "zalki", "logs", "zalki.jsonl")
			if _, _, err := execute(t, home, "", "version", "--log-file", explicit); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(explicit); err != nil {
				t.Fatal("explicit sink was incorrectly treated as lazy", err)
			}
		})
	}
}

func TestConfigRuntimeSilentPluginProxy(t *testing.T) {
	home := configTestHome(t)
	path := filepath.Join(home, ".config", "zalki", "config.json")
	writeConfigFixture(t, path, `{"logging":{"level":"debug","file":"unused.jsonl"}}`)
	out, diagnostic, err := execute(t, home, "", "plugins", "read", "fixture", "--session", "codex:00000000-0000-4000-8000-000000000001", "--message", "00000000-0000-4000-8000-000000000002")
	if err == nil || out != "" || diagnostic != "" {
		t.Fatalf("proxy diagnostics changed: %v %q %q", err, out, diagnostic)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "unused.jsonl")); !os.IsNotExist(err) {
		t.Fatal("service-only resolution opened the file logger", err)
	}
}

func TestConfigRuntimePruneRetention(t *testing.T) {
	home := configTestHome(t)
	state := filepath.Join(home, "registry")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	from, key, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	to, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, _, _, err := store.ReserveMessage(bus.SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: model.NewUUID(), Body: "retained history"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(from.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".config", "zalki", "config.json")
	writeConfigFixture(t, path, `{"prune":{"retired_older_than":"0"},"messages":{"max_body_bytes":4},"logging":{"level":"off"}}`)
	run := func(extra ...string) bus.PruneReport {
		t.Helper()
		args := append([]string{"--state", state, "prune", "--json"}, extra...)
		out, diagnostic, err := execute(t, home, "", args...)
		var report bus.PruneReport
		if err != nil || diagnostic != "" || json.Unmarshal([]byte(out), &report) != nil {
			t.Fatalf("configured prune: %v %q %s", err, diagnostic, out)
		}
		return report
	}
	if report := run("--dry-run"); len(report.DeletedSessions) != 1 {
		t.Fatal("file retention was ignored", report.DeletedSessions)
	}
	if report := run("--dry-run", "--retired-older-than", "24h"); len(report.DeletedSessions) != 0 {
		t.Fatal("prune-local flag did not override the file", report.DeletedSessions)
	}
	writeConfigFixture(t, path, `{"prune":{"retired_older_than":"168h"},"messages":{"max_body_bytes":4},"logging":{"level":"off"}}`)
	if report := run("--dry-run", "--retired-older-than", "0"); len(report.DeletedSessions) != 1 {
		t.Fatal("explicit zero flag was treated as absent", report.DeletedSessions)
	}
	writeConfigFixture(t, path, `{"prune":{"retired_older_than":"0"},"messages":{"max_body_bytes":4},"logging":{"level":"off"}}`)
	if report := run(); len(report.DeletedSessions) != 1 || report.DryRun {
		t.Fatal("file retention did not apply", report.DeletedSessions)
	}
	if _, err := os.Stat(filepath.Join(state, "messages", msg.ID+".json")); err != nil {
		t.Fatal("prune deleted message history", err)
	}
}

func TestConfigRuntimeBodyCap(t *testing.T) {
	home := configTestHome(t)
	state := filepath.Join(home, "registry")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	from, key, err := store.Register("cursor", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	to, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(to.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	writeConfigFixture(t, filepath.Join(home, ".config", "zalki", "config.json"), `{"messages":{"max_body_bytes":4},"logging":{"level":"off"}}`)
	t.Setenv("ZALKI_CAPABILITY", key)
	input, err := json.Marshal(map[string]string{"actor": from.ID, "to": to.ID, "message_id": model.NewUUID(), "body": "12345678"})
	if err != nil {
		t.Fatal(err)
	}
	out, diagnostic, err := execute(t, home, string(input), "--state", state, "send")
	if model.ErrorCodeOf(err) != model.CodeInvalidInput || err.Error() != "invalid_input: body is 8 UTF-8 bytes; configured maximum is 4 bytes" || out != "" || diagnostic != "" {
		t.Fatalf("runtime cap differs from configured cap: %v %q %q", err, out, diagnostic)
	}
	for _, dir := range []string{"messages", "flood", "open-messages"} {
		entries, err := os.ReadDir(filepath.Join(state, dir))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatal("oversize CLI send changed admission state", dir)
		}
	}
}

// The configured "no activity" time reaches the list: with a very short limit a
// session that was busy a moment ago shows the time; with 0 the rule is off.
func TestConfigRuntimeBusyStaleAfter(t *testing.T) {
	home := configTestHome(t)
	state := filepath.Join(home, "registry")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(session.ID, model.StateBusy, false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	path := filepath.Join(home, ".config", "zalki", "config.json")
	list := func(limit string) string {
		t.Helper()
		writeConfigFixture(t, path, `{"sessions":{"busy_stale_after":"`+limit+`"},"logging":{"level":"off"}}`)
		out, diagnostic, err := execute(t, home, "", "--state", state, "list")
		if err != nil || diagnostic != "" {
			t.Fatalf("list with limit %s: %v %q", limit, err, diagnostic)
		}
		return out
	}
	if out := list("1ms"); !strings.Contains(out, "busy (no activity for 0 min)") {
		t.Fatalf("a short limit was ignored: %s", out)
	}
	if out := list("0"); strings.Contains(out, "no activity") || !strings.Contains(out, "busy") {
		t.Fatalf("limit 0 did not turn the rule off: %s", out)
	}
	if out := list("30m"); strings.Contains(out, "no activity") {
		t.Fatalf("a recent busy session was shown as stale: %s", out)
	}
}

// ageSession rewrites the time of the last activity in a session record, as if
// the session had been quiet for that long.
func ageSession(t *testing.T, state, id string, ago time.Duration) {
	t.Helper()
	path := filepath.Join(state, "sessions", strings.ReplaceAll(id, ":", "_")+".json")
	record := sessionRecord(t, state, id)
	record["updated_at"] = time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// sessionRecord reads a session record as stored.
func sessionRecord(t *testing.T, state, id string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(state, "sessions", strings.ReplaceAll(id, ":", "_")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

// idleFixture has one session that was quiet for five days and one that is fresh,
// both of unknown owner. run runs a command on its state.
type idleFixture struct {
	t           *testing.T
	home, state string
	idle, fresh model.Session
}

func newIdleFixture(t *testing.T) idleFixture {
	t.Helper()
	home := configTestHome(t)
	state := filepath.Join(home, "registry")
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	idle, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	ageSession(t, state, idle.ID, 5*24*time.Hour)
	return idleFixture{t: t, home: home, state: state, idle: idle, fresh: fresh}
}

func (f idleFixture) run(args ...string) (string, string) {
	f.t.Helper()
	out, diagnostic, err := execute(f.t, f.home, "", append([]string{"--state", f.state}, args...)...)
	if err != nil {
		f.t.Fatalf("%v: %v %q", args, err, diagnostic)
	}
	return out, diagnostic
}

func (f idleFixture) config(raw string) {
	f.t.Helper()
	writeConfigFixture(f.t, filepath.Join(f.home, ".config", "zalki", "config.json"), raw)
}

// The list hides sessions of unknown owner that were idle for days; the
// configured time decides.
func TestIdleSessionsAreHiddenFromTheList(t *testing.T) {
	f := newIdleFixture(t)
	f.config(`{"logging":{"level":"off"}}`)
	out, note := f.run("list")
	if strings.Contains(out, f.idle.ID) || !strings.Contains(out, f.fresh.ID) || !strings.Contains(note, "1 idle session is hidden (no activity for more than 3 days, owner not known).") {
		t.Fatalf("default list:\n%s\nstderr %q", out, note)
	}
	if out, note := f.run("list", "--all"); !strings.Contains(out, f.idle.ID) || note != "" {
		t.Fatalf("list --all:\n%s\nstderr %q", out, note)
	}
	for _, limit := range []string{"0", "200h"} {
		f.config(`{"list":{"hide_idle_after":"` + limit + `"},"logging":{"level":"off"}}`)
		if out, note := f.run("list"); !strings.Contains(out, f.idle.ID) || note != "" {
			t.Fatalf("hide_idle_after %s:\n%s\nstderr %q", limit, out, note)
		}
	}
}

// prune --idle-older-than retires such sessions only when asked; the preview
// changes nothing.
func TestPruneRetiresIdleSessionsOnlyOnRequest(t *testing.T) {
	f := newIdleFixture(t)
	f.config(`{"logging":{"level":"off"}}`)
	if out, _ := f.run("prune", "--dry-run"); out != "Nothing to clean up.\n" {
		t.Fatalf("prune with no window: %q", out)
	}
	out, _ := f.run("prune", "--idle-older-than", "48h", "--dry-run")
	if out != "Preview only, nothing changed. It would retire 1 idle session.\nNext: to apply, run the same command without --dry-run.\n" {
		t.Fatalf("idle preview: %q", out)
	}
	if sessionRecord(t, f.state, f.idle.ID)["retired"] == true {
		t.Fatal("the preview retired the session")
	}
	if out, _ := f.run("prune", "--idle-older-than", "48h"); out != "Done: retired 1 idle session. Message history was kept.\n" {
		t.Fatalf("idle prune: %q", out)
	}
	if record := sessionRecord(t, f.state, f.idle.ID); record["retired"] != true || record["retired_reason"] != model.IdleRetirementReason {
		t.Fatalf("the idle session was not retired: %v", record)
	}
	if sessionRecord(t, f.state, f.fresh.ID)["retired"] == true {
		t.Fatal("the fresh session was retired")
	}
	if _, _, err := execute(t, f.home, "", "--state", f.state, "prune", "--idle-older-than", "-1h"); err == nil {
		t.Fatal("a negative idle window was accepted")
	}
}

// openAttemptStartedAgo stores an open attempt of a send that started the given time ago, for a chat that is then
// retired, and returns the path of the message file.
func openAttemptStartedAgo(t *testing.T, home, state string, ago time.Duration) string {
	t.Helper()
	store, err := bus.NewStore(state, adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	from, key, err := store.Register("cursor", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	to, _, err := store.Register("codex", model.NewUUID(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, _, _, err := store.ReserveMessage(bus.SendRequest{Actor: from.ID, Capability: key, To: to.ID, MessageID: model.NewUUID(), Body: "never finished"})
	if err != nil || msg.Status != model.StatusAttempting {
		t.Fatalf("the reserved message is not an open attempt: %+v %v", msg, err)
	}
	file := filepath.Join(state, "messages", msg.ID+".json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-ago).UTC().Format(time.RFC3339Nano)
	record["created_at"], record["history"] = started, []map[string]any{{"at": started, "status": "attempting"}}
	if raw, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(to.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	return file
}

// messages.unconfirmed_after reaches the prune: an open attempt for a retired chat becomes unknown after the
// configured time, never before, and not at all when the time is 0.
func TestConfigRuntimeUnconfirmedAfter(t *testing.T) {
	home := configTestHome(t)
	state := filepath.Join(home, "registry")
	file := openAttemptStartedAgo(t, home, state, 20*time.Minute)
	status := func() model.DeliveryStatus {
		t.Helper()
		var got model.Message
		data, err := os.ReadFile(file)
		if err != nil || json.Unmarshal(data, &got) != nil {
			t.Fatal("cannot read the message", err)
		}
		return got.Status
	}
	prune := func(setting string) {
		t.Helper()
		writeConfigFixture(t, filepath.Join(home, ".config", "zalki", "config.json"), `{"messages":{"unconfirmed_after":"`+setting+`"},"logging":{"level":"off"}}`)
		if _, diagnostic, err := execute(t, home, "", "--state", state, "prune", "--json"); err != nil || diagnostic != "" {
			t.Fatalf("prune: %v %q", err, diagnostic)
		}
	}
	for _, setting := range []string{"30m", "0"} {
		if prune(setting); status() != model.StatusAttempting {
			t.Fatalf("with %s the message changed to %s", setting, status())
		}
	}
	if prune("10m"); status() != model.StatusUnknownTimeout {
		t.Fatalf("with 10m the message is %s", status())
	}
}
