package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
)

// The doctor reads the files the installer wrote. These tests write the declared
// patches by hand into a temporary home: the real installer is used in the tests
// of package adapters.

const diagnoseBinary = "/opt/zalki tools/zalki"

type diagnoseFixture struct {
	home  string
	input agent.DiagnosticInput
}

func newDiagnoseFixture(t *testing.T) diagnoseFixture {
	t.Helper()
	home := t.TempDir()
	in := agent.DiagnosticInput{
		Home: home, StateDir: filepath.Join(home, "state"), ConfigFile: filepath.Join(home, "config.json"), Binary: diagnoseBinary,
		Found: true, Version: "1.5.18",
	}
	f := diagnoseFixture{home: home, input: in}
	files := New(true).Configuration(diagnoseBinary, []string{"--config", in.ConfigFile, "--state", in.StateDir})
	f.write(t, hooksPath, files[0].JSON)
	f.write(t, mcpPath, files[1].JSON)
	f.input.RecordedTargets = map[string]string{hooksPath: f.path(hooksPath), mcpPath: f.path(mcpPath)}
	return f
}

func (f diagnoseFixture) path(declared string) string {
	return filepath.Join(f.home, filepath.FromSlash(declared))
}

func (f diagnoseFixture) write(t *testing.T, declared string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	f.writeRaw(t, declared, string(raw))
}

func (f diagnoseFixture) writeRaw(t *testing.T, declared, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(declared)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path(declared), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// edit changes one of the files the way a user could.
func (f diagnoseFixture) edit(t *testing.T, declared string, change func(map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(f.path(declared))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	change(top)
	f.write(t, declared, top)
}

func (f diagnoseFixture) diagnose(t *testing.T) diagnostic {
	t.Helper()
	key, section := New(true).Diagnose(f.input)
	got, ok := section.(diagnostic)
	if key != "antigravity" || !ok {
		t.Fatalf("section %q has type %T", key, section)
	}
	if _, err := json.Marshal(section); err != nil {
		t.Fatalf("the section cannot be encoded: %v", err)
	}
	return got
}

func (d diagnostic) codes() string {
	codes := make([]string, 0, len(d.Problems))
	for _, p := range d.Problems {
		codes = append(codes, p.Code)
	}
	return strings.Join(codes, ",")
}

func requireDiagnosis(t *testing.T, got diagnostic, status, codes string) {
	t.Helper()
	if got.Status != status || got.codes() != codes {
		t.Fatalf("status %q with problems [%s], want %q with [%s]: %+v", got.Status, got.codes(), status, codes, got)
	}
}

func TestDiagnoseAcceptsWhatTheInstallerWrote(t *testing.T) {
	got := newDiagnoseFixture(t).diagnose(t)
	requireDiagnosis(t, got, "ok", "")
	if got.Message != "Antigravity: the Zalki hooks and MCP entry are installed." {
		t.Fatalf("message = %q", got.Message)
	}
}

func TestDiagnoseIgnoresWhatOtherToolsAndTheUserKeepInTheFiles(t *testing.T) {
	f := newDiagnoseFixture(t)
	f.edit(t, hooksPath, func(top map[string]any) {
		top["other-tool"] = map[string]any{"enabled": false, "Stop": []any{map[string]any{"type": "command", "command": "echo hi"}}}
		top["zalki"].(map[string]any)["note"] = "mine"
	})
	f.edit(t, mcpPath, func(top map[string]any) {
		servers := top["mcpServers"].(map[string]any)
		servers["other"] = map[string]any{"command": "x"}
		servers["zalki"].(map[string]any)["env"] = map[string]any{"A": "b"}
	})
	requireDiagnosis(t, f.diagnose(t), "ok", "")
}

func TestDiagnoseReportsAnEntryTheUserDisabled(t *testing.T) {
	f := newDiagnoseFixture(t)
	f.edit(t, hooksPath, func(top map[string]any) { top["zalki"].(map[string]any)["enabled"] = false })
	got := f.diagnose(t)
	requireDiagnosis(t, got, "attention", "entry_disabled")
	want := `Antigravity: the "zalki" entry has "enabled": false, so Antigravity does not run the Zalki hooks. Remove that key to turn them on.`
	if got.Problems[0].Message != want {
		t.Fatalf("message = %q, want %q", got.Problems[0].Message, want)
	}
	f.edit(t, hooksPath, func(top map[string]any) { top["zalki"].(map[string]any)["enabled"] = true })
	requireDiagnosis(t, f.diagnose(t), "ok", "")
}

func TestDiagnoseReportsTheOtherProblemsOfTheHooksFile(t *testing.T) {
	for name, test := range map[string]struct {
		change func(map[string]any)
		codes  string
	}{
		"no zalki entry":    {func(top map[string]any) { delete(top, "zalki") }, "entry_missing"},
		"entry is a string": {func(top map[string]any) { top["zalki"] = "x" }, "entry_missing"},
		"an event is gone":  {func(top map[string]any) { delete(top["zalki"].(map[string]any), "PreInvocation") }, "event_missing"},
		"a command differs": {func(top map[string]any) {
			top["zalki"].(map[string]any)["Stop"].([]any)[0].(map[string]any)["command"] = "mine"
		}, "command_differs"},
		"an added handler": {func(top map[string]any) {
			e := top["zalki"].(map[string]any)
			e["Stop"] = append(e["Stop"].([]any), map[string]any{"command": "x"})
		}, "command_differs"},
		"disabled and moved": {func(top map[string]any) {
			top["zalki"].(map[string]any)["enabled"] = false
			delete(top["zalki"].(map[string]any), "Stop")
		}, "event_missing,entry_disabled"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			f.edit(t, hooksPath, test.change)
			requireDiagnosis(t, f.diagnose(t), "attention", test.codes)
		})
	}
}

func TestDiagnoseReportsTheSameHookUnderAnotherName(t *testing.T) {
	for name, command := range map[string]string{
		"quoted":      "'/opt/zalki tools/zalki' 'hook' '--agent' 'antigravity'",
		"equals sign": "zalki hook --agent=antigravity",
		"env prefix":  "ZALKI_X=1 /usr/local/bin/zalki hook --agent antigravity > /dev/null",
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			f.edit(t, hooksPath, func(top map[string]any) {
				top["copy-of-zalki"] = map[string]any{"Stop": []any{map[string]any{"type": "command", "command": command}}}
				top["innocent"] = map[string]any{"Stop": []any{map[string]any{"type": "command", "command": "echo hook --agent claude"}}}
			})
			got := f.diagnose(t)
			requireDiagnosis(t, got, "attention", "duplicate_hook")
			want := "Antigravity: the entries copy-of-zalki also run the Zalki hook, so it runs twice. Delete the extra entry."
			if got.Problems[0].Message != want {
				t.Fatalf("message = %q, want %q", got.Problems[0].Message, want)
			}
		})
	}
}

func TestDiagnoseReportsTheMCPFileProblems(t *testing.T) {
	for name, test := range map[string]struct {
		change func(map[string]any)
		codes  string
	}{
		"no zalki server": {func(top map[string]any) { delete(top["mcpServers"].(map[string]any), "zalki") }, "mcp_entry_missing"},
		"no servers":      {func(top map[string]any) { delete(top, "mcpServers") }, "mcp_entry_missing"},
		"a command differs": {func(top map[string]any) {
			top["mcpServers"].(map[string]any)["zalki"].(map[string]any)["command"] = "mine"
		}, "mcp_entry_differs"},
		"an arg differs": {func(top map[string]any) {
			top["mcpServers"].(map[string]any)["zalki"].(map[string]any)["args"] = []any{"mcp"}
		}, "mcp_entry_differs"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			f.edit(t, mcpPath, test.change)
			requireDiagnosis(t, f.diagnose(t), "attention", test.codes)
		})
	}
}

func TestDiagnoseReportsFilesItCannotUse(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		if err := os.Remove(f.path(hooksPath)); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(f.path(mcpPath)); err != nil {
			t.Fatal(err)
		}
		got := f.diagnose(t)
		requireDiagnosis(t, got, "attention", "hooks_file_missing_file,mcp_file_missing_file")
		if want := "Antigravity: the hooks file is missing file. Run zalki upgrade, or fix the file."; got.Problems[0].Message != want {
			t.Fatalf("message = %q", got.Problems[0].Message)
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		f.writeRaw(t, hooksPath, `{"zalki":`)
		f.writeRaw(t, mcpPath, `[1]`)
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_invalid_data,mcp_file_invalid_data")
	})
	t.Run("a link", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		target := filepath.Join(f.home, "elsewhere.json")
		if err := os.Rename(f.path(hooksPath), target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, f.path(hooksPath)); err != nil {
			t.Skipf("links are not available: %v", err)
		}
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_unsafe_file")
	})
	t.Run("a folder", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		if err := os.Remove(f.path(hooksPath)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.path(hooksPath), 0o700); err != nil {
			t.Fatal(err)
		}
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_unsafe_file")
	})
	t.Run("too big", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		f.writeRaw(t, hooksPath, `{"a":"`+strings.Repeat("x", maxClientFile)+`"}`)
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_unsafe_file")
	})
}

func TestDiagnoseUsesTheFileTheRecordNames(t *testing.T) {
	f := newDiagnoseFixture(t)
	custom := filepath.Join(f.home, "elsewhere", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(custom), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.path(hooksPath), custom); err != nil {
		t.Fatal(err)
	}
	requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_missing_file")
	f.input.RecordedTargets[hooksPath] = custom
	requireDiagnosis(t, f.diagnose(t), "ok", "")
}

func TestDiagnoseKnowsWhenZalkiIsNotInstalledForAntigravity(t *testing.T) {
	f := newDiagnoseFixture(t)
	f.input.RecordReason, f.input.RecordedTargets = "missing_file", nil
	requireDiagnosis(t, f.diagnose(t), "ok", "") // no record, but the entries are there: judge the files
	f.edit(t, hooksPath, func(top map[string]any) { delete(top, "zalki") })
	got := f.diagnose(t)
	requireDiagnosis(t, got, "not_installed", "")
	if got.Message != "Antigravity: Zalki is not installed for Antigravity. Run zalki install." {
		t.Fatalf("message = %q", got.Message)
	}
	if err := os.Remove(f.path(hooksPath)); err != nil {
		t.Fatal(err)
	}
	requireDiagnosis(t, f.diagnose(t), "not_installed", "")
}

func TestDiagnoseCannotVerifyWithoutTheFactsItNeeds(t *testing.T) {
	for name, change := range map[string]func(*agent.DiagnosticInput){
		"a relative binary":   func(in *agent.DiagnosticInput) { in.Binary = "zalki" },
		"no binary":           func(in *agent.DiagnosticInput) { in.Binary = "" },
		"a relative home":     func(in *agent.DiagnosticInput) { in.Home = "home" },
		"an invalid record":   func(in *agent.DiagnosticInput) { in.RecordReason = "invalid_data" },
		"an ambiguous record": func(in *agent.DiagnosticInput) { in.RecordReason = "ambiguous_ownership" },
		"an unsafe record":    func(in *agent.DiagnosticInput) { in.RecordReason = "unsafe_file" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			change(&f.input)
			got := f.diagnose(t)
			requireDiagnosis(t, got, "cannot_verify", "")
			if !strings.HasPrefix(got.Message, "Antigravity: cannot verify the Zalki entries") {
				t.Fatalf("message = %q", got.Message)
			}
		})
	}
}

const permissionNoteText = "Antigravity: no allow rule for the Zalki tools was found in .gemini/config/config.json. If agy asks to approve a Zalki tool, approve it, or add mcp(zalki/*) to its allow rules; a headless agy run denies the tools without it."

// The doctor says when no allow rule covers the Zalki tools, as a note: the status stays ok.
func TestDiagnoseNotesAMissingToolPermissionRule(t *testing.T) {
	for name, test := range map[string]struct {
		config string // "" = no file
		note   bool
	}{
		"no file":                      {"", false},
		"no permissions":               {`{"theme":"dark"}`, true},
		"no allow list":                {`{"permissions":{"deny":[]}}`, true},
		"an empty allow list":          {`{"permissions":{"allow":[]}}`, true},
		"rules for other things":       {`{"permissions":{"allow":["command(ls)","mcp(other/*)"]}}`, true},
		"every mcp tool":               {`{"permissions":{"allow":["mcp(*)"]}}`, false},
		"every Zalki tool":             {`{"permissions":{"allow":["command(ls)","mcp(zalki/*)"]}}`, false},
		"one Zalki tool":               {`{"permissions":{"allow":["mcp(zalki/send_message)"]}}`, false},
		"permissions is not an object": {`{"permissions":"all"}`, false},
		"allow is not a list":          {`{"permissions":{"allow":"mcp(*)"}}`, false},
		"a rule that is not a string":  {`{"permissions":{"allow":[1]}}`, false},
		"invalid JSON":                 {`{"permissions":`, false},
		"not an object":                {`[1]`, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			if test.config != "" {
				f.writeRaw(t, permissionRulesPath, test.config)
			}
			got := f.diagnose(t)
			requireDiagnosis(t, got, "ok", "")
			want := []string{}
			if test.note {
				want = []string{permissionNoteText}
			}
			if !reflect.DeepEqual(got.Notes, want) {
				t.Fatalf("notes = %q, want %q", got.Notes, want)
			}
		})
	}
	t.Run("a folder", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		if err := os.MkdirAll(f.path(permissionRulesPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if got := f.diagnose(t); len(got.Notes) != 0 {
			t.Fatalf("notes = %q, want none for a file that cannot be read", got.Notes)
		}
	})
}

// The doctor checklist says it as a note with the fix; with the rule, or with a
// file this code does not know, or without the client, it says nothing.
func TestChecksNoteAMissingToolPermissionRule(t *testing.T) {
	f := newDiagnoseFixture(t)
	adapter := New(true)
	f.writeRaw(t, permissionRulesPath, `{"permissions":{"allow":["mcp(other/*)"]}}`)
	got := adapter.Checks(f.input)
	if len(got) != 1 || got[0].Status != "note" || !strings.Contains(got[0].Name, "no allow rule") || !strings.Contains(got[0].Fix, "mcp(zalki/*)") {
		t.Fatalf("checks = %+v", got)
	}
	f.writeRaw(t, permissionRulesPath, `{"permissions":{"allow":["mcp(zalki/*)"]}}`)
	if got := adapter.Checks(f.input); len(got) != 0 {
		t.Fatalf("a covered rule gave %+v", got)
	}
	f.writeRaw(t, permissionRulesPath, `[1,2]`)
	if got := adapter.Checks(f.input); len(got) != 0 {
		t.Fatalf("an unknown shape gave %+v", got)
	}
	f.writeRaw(t, permissionRulesPath, `{"permissions":{"allow":[]}}`)
	absent := f.input
	absent.Found = false
	if got := adapter.Checks(absent); len(got) != 0 {
		t.Fatalf("a client that is not installed gave %+v", got)
	}
	// A relative home must never be read relative to the current folder: put a
	// rules file there that would otherwise give the note.
	here := t.TempDir()
	t.Chdir(here)
	if err := os.MkdirAll(filepath.Join(here, ".gemini", "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(here, filepath.FromSlash(permissionRulesPath)), []byte(`{"permissions":{"allow":["mcp(other/*)"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	relative := f.input
	relative.Home = "."
	if got := adapter.Checks(relative); len(got) != 0 {
		t.Fatalf("a relative home was read relative to the current folder: %+v", got)
	}
	relative.Home = here
	if got := adapter.Checks(relative); len(got) != 1 {
		t.Fatalf("the same folder as an absolute home gave %+v", got)
	}
}

// Reply support needs a rule that covers reply_message: a rule for send_message
// alone gets its own line, the empty list keeps its old line, and a file this code
// does not know says nothing.
func TestChecksReplyNeedsItsOwnAllowRule(t *testing.T) {
	for name, test := range map[string]struct {
		config string
		name   string // start of the one check, "" = none
	}{
		"empty list":     {`{"permissions":{"allow":[]}}`, "Antigravity: no allow rule for the Zalki tools"},
		"send only":      {`{"permissions":{"allow":["mcp(zalki/send_message)"]}}`, "Antigravity: no allow rule for reply_message"},
		"other tools":    {`{"permissions":{"allow":["mcp(zalki/list_agents)","mcp(zalki/send_message)"]}}`, "Antigravity: no allow rule for reply_message"},
		"lookalike":      {`{"permissions":{"allow":["mcp(zalki/reply_message_x)"]}}`, "Antigravity: no allow rule for reply_message"},
		"reply only":     {`{"permissions":{"allow":["mcp(zalki/reply_message)"]}}`, ""},
		"every Zalki":    {`{"permissions":{"allow":["mcp(zalki/*)"]}}`, ""},
		"every mcp tool": {`{"permissions":{"allow":["mcp(*)"]}}`, ""},
		"unknown shape":  {`{"permissions":{"allow":"mcp(*)"}}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDiagnoseFixture(t)
			f.writeRaw(t, permissionRulesPath, test.config)
			got := New(true).Checks(f.input)
			if test.name == "" {
				if len(got) != 0 {
					t.Fatalf("checks = %+v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0].Name != test.name || got[0].Status != "note" || !got[0].Reply || !strings.Contains(got[0].Fix, "mcp(zalki/") {
				t.Fatalf("checks = %+v, want one note %q that limits replies", got, test.name)
			}
		})
	}
}

func TestChecksShowWakeNotesAlongsidePermissionNotes(t *testing.T) {
	f := newDiagnoseFixture(t)
	executable := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(executable, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	oldLook, oldOwned := lookAgy, ownedByUser
	t.Cleanup(func() { lookAgy, ownedByUser = oldLook, oldOwned })
	lookAgy = func() (string, error) { return executable, nil }
	ownedByUser = func(os.FileInfo) bool { return false }

	in := f.input
	in.HasSessions = true
	tests := []struct {
		name       string
		config     string
		permission string
	}{
		{"no tools", `{"permissions":{"allow":[]}}`, "Antigravity: no allow rule for the Zalki tools"},
		{"send only", `{"permissions":{"allow":["mcp(zalki/send_message)"]}}`, "Antigravity: no allow rule for reply_message"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f.writeRaw(t, permissionRulesPath, test.config)
			checks := New(true).Checks(in)
			want := []string{
				test.permission,
				"Antigravity: a chat is asked once for each start or resume to run the wake helper",
				"Antigravity: the agy program is not owned by you, so the wake helper will not start and idle chats are not woken",
			}
			if len(checks) != len(want) {
				t.Fatalf("checks = %+v, want %q", checks, want)
			}
			for i, name := range want {
				if checks[i].Name != name || checks[i].Status != "note" || checks[i].Reply != (i == 0) {
					t.Errorf("check %d = %+v, want note %q with Reply=%t", i, checks[i], name, i == 0)
				}
			}
		})
	}
}

// A settings file is one complete JSON document: a second document after it is
// invalid data, while spaces after it and keys Zalki does not know are fine.
func TestDiagnoseRequiresOneCompleteJSONDocument(t *testing.T) {
	t.Run("more than one document", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		for _, path := range []string{hooksPath, mcpPath} {
			raw, err := os.ReadFile(f.path(path))
			if err != nil {
				t.Fatal(err)
			}
			f.writeRaw(t, path, string(raw)+`{"another": 1}`)
		}
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_invalid_data,mcp_file_invalid_data")
	})
	t.Run("text that is not JSON after the document", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		for _, path := range []string{hooksPath, mcpPath} {
			raw, err := os.ReadFile(f.path(path))
			if err != nil {
				t.Fatal(err)
			}
			f.writeRaw(t, path, string(raw)+"garbage")
		}
		requireDiagnosis(t, f.diagnose(t), "attention", "hooks_file_invalid_data,mcp_file_invalid_data")
	})
	t.Run("a complete document with spaces after it and unknown keys", func(t *testing.T) {
		f := newDiagnoseFixture(t)
		raw, err := os.ReadFile(f.path(hooksPath))
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]any
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		top["somethingNative"] = map[string]any{"unrelated": true}
		changed, err := json.Marshal(top)
		if err != nil {
			t.Fatal(err)
		}
		f.writeRaw(t, hooksPath, string(changed)+" \n\n")
		if got := f.diagnose(t); got.Status != "ok" {
			t.Fatalf("status = %q, problems %+v", got.Status, got.Problems)
		}
	})
}
