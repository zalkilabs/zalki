package bus

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zalkilabs/zalki/internal/buildinfo"
	"github.com/zalkilabs/zalki/internal/model"
)

func TestDiagnosticSessionScanCompleteness(t *testing.T) {
	store := fixtureStore(t)
	t.Setenv("PATH", t.TempDir())
	report, err := store.Diagnostics(t.Context())
	if err != nil || !report.SessionScanComplete || len(report.Sessions) != 0 {
		t.Fatal("D12_EMPTY_COMPLETE_SCAN", err, report)
	}
	from, _, _, _ := registerPair(t, store, "codex", "cursor")
	path, err := store.sessionPath(from.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err = store.Diagnostics(t.Context())
	if err != nil || report.SessionScanComplete {
		t.Fatal("D12_SKIPPED_SCAN_IS_INCOMPLETE", err, report)
	}
	raw, err := json.Marshal(report)
	if err != nil || bytes.Contains(raw, []byte("SessionScanComplete")) || bytes.Contains(raw, []byte("session_scan_complete")) {
		t.Fatal("D12_COMPLETENESS_FIELD_PRIVATE", err)
	}
}

// The doctor report names this process: the runtime block is built from
// the executable captured at start, not from an empty value.
func TestCurrentRuntimeInfoDescribesThisProcess(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, info RuntimeInfo) {
		t.Helper()
		if info.Role != "cli" || info.Version != buildinfo.Version || info.PID != os.Getpid() || info.Binary != path || info.StartedAt == "" {
			t.Fatalf("runtime identity is wrong: %+v", info)
		}
		if info.LoadedBuild == "" || info.DiskBuild != info.LoadedBuild || info.NeedsRestart || info.BuildError != "" {
			t.Fatalf("runtime build state is wrong: %+v", info)
		}
	}
	t.Run("current runtime info", func(t *testing.T) { check(t, currentRuntimeInfo()) })
	t.Run("service without a tracked runtime", func(t *testing.T) { check(t, (&Service{Store: fixtureStore(t)}).RuntimeInfo()) })
	t.Run("doctor report", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		report, err := fixtureStore(t).Diagnostics(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		check(t, report.Runtime)
	})
}

func scanSessionIssues(t *testing.T, store Store) []sessionIssue {
	t.Helper()
	var issues []sessionIssue
	err := store.readLocked(func() error {
		var err error
		_, issues, err = store.scanSessions()
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

// A session file whose name is not a canonical session name is skipped and
// reported. Without the issue the doctor would call the scan complete.
func TestSessionScanReportsAFileWithANoncanonicalName(t *testing.T) {
	store := fixtureStore(t)
	t.Setenv("PATH", t.TempDir())
	const name = "cursor_not-a-uuid.json"
	if err := os.MkdirAll(filepath.Join(store.dir, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.dir, "sessions", name), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, want := scanSessionIssues(t, store), []sessionIssue{{name, "session_identity_mismatch"}}; !slices.Equal(got, want) {
		t.Fatalf("issues = %v, want %v", got, want)
	}
	report, err := store.Diagnostics(t.Context())
	if err != nil || report.SessionScanComplete {
		t.Fatal("A_SKIPPED_NAME_MUST_MAKE_THE_SCAN_INCOMPLETE", err, report.SessionScanComplete)
	}
	for _, note := range []string{
		"Skipped 1 unreadable or unsupported session records.",
		"Skipped 1 session records with noncanonical filenames.",
	} {
		if !slices.Contains(report.Notes, note) {
			t.Fatalf("missing note %q in %q", note, report.Notes)
		}
	}
}

// A session file with a canonical name whose record belongs to another session
// is skipped and reported with the same reason.
func TestSessionScanReportsARecordThatNamesAnotherSession(t *testing.T) {
	store := fixtureStore(t)
	session, _ := register(t, store, "cursor")
	raw, err := os.ReadFile(mustSessionPath(t, store, session.ID))
	if err != nil {
		t.Fatal(err)
	}
	other := "cursor:" + newID()
	if err := os.WriteFile(mustSessionPath(t, store, other), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if got, want := scanSessionIssues(t, store), []sessionIssue{{other, "session_identity_mismatch"}}; !slices.Equal(got, want) {
		t.Fatalf("issues = %v, want %v", got, want)
	}
}

func TestPrunePreservesQuietAndUnknownOwnersAndMessageJournal(t *testing.T) {
	p := selfProcess(t)
	store := fixtureStore(t)
	from, key, dead, _ := registerPair(t, store, "codex", "cursor")
	quiet, _, unknown, _ := registerPair(t, store, "cursor", "cursor")
	msg, err := (&Service{Store: store}).Send(context.Background(), SendRequest{Actor: from.ID, Capability: key, To: dead.ID, MessageID: newID(), Body: "retain history"})
	if err != nil {
		t.Fatal(err)
	}
	dead.Owner = &model.ProcessRef{PID: p.PID, Start: "previous-process-at-this-pid", Role: "client"}
	quiet.Owner = &model.ProcessRef{PID: p.PID, Start: p.Start, Role: "backend"}
	quiet.UpdatedAt = "2000-01-01T00:00:00.000000000Z"
	for _, v := range []model.Session{dead, quiet} {
		if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(filepath.Join(store.dir, "messages", msg.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := store.Prune(true, nil)
	if err != nil || len(report.Sessions) != 1 || report.Sessions[0].ID != dead.ID {
		t.Fatalf("bad preview: %+v %v", report, err)
	}
	stored, _ := store.session(dead.ID)
	if stored.Retired {
		t.Fatal("dry-run changed registration")
	}
	listed, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, v := range listed {
		seen[v.ID] = true
	}
	if seen[dead.ID] || !seen[quiet.ID] || !seen[unknown.ID] {
		t.Fatal("discovery guessed liveness or included an exited owner")
	}
	if _, err := (&Service{Store: store}).Send(context.Background(), SendRequest{Actor: from.ID, Capability: key, To: dead.ID, MessageID: newID(), Body: "must not deliver"}); err == nil {
		t.Fatal("sent to exited owner before prune")
	}
	report, err = store.Prune(false, nil)
	if err != nil || len(report.Sessions) != 1 {
		t.Fatalf("prune failed: %+v %v", report, err)
	}
	stored, _ = store.session(dead.ID)
	if !stored.Retired || stored.RetiredReason != "owner_exited" {
		t.Fatal("prune did not record exit reason")
	}
	after, _ := os.ReadFile(filepath.Join(store.dir, "messages", msg.ID+".json"))
	if string(before) != string(after) {
		t.Fatal("cleanup changed historical messages or receipts")
	}
	if repeat, err := store.Prune(false, nil); err != nil || len(repeat.Sessions) != 0 {
		t.Fatal("prune was not idempotent", err)
	}
}

func TestExplicitPruneValidatesAllSelections(t *testing.T) {
	store := fixtureStore(t)
	known, _ := register(t, store, "cursor")
	if _, err := store.Prune(false, []string{known.ID, "cursor:" + newID()}); err == nil {
		t.Fatal("accepted nonexistent selection")
	}
	v, _ := store.session(known.ID)
	if v.Retired {
		t.Fatal("partially applied invalid selections")
	}
	if _, err := store.Prune(false, []string{"cursor:reviewer"}); err == nil {
		t.Fatal("cleanup accepted a name instead of exact identity")
	}
	if report, err := store.Prune(false, []string{known.ID}); err != nil || len(report.Sessions) != 1 || report.Sessions[0].Reason != "explicit_cleanup" {
		t.Fatalf("explicit cleanup failed: %+v %v", report, err)
	}
}

func TestRuntimeHealthDetectsAtomicBinaryReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "zalki")
	if err := os.WriteFile(path, []byte("old executable"), 0700); err != nil {
		t.Fatal(err)
	}
	old, err := binaryDigest(path)
	if err != nil {
		t.Fatal(err)
	}
	info := RuntimeInfo{Binary: path, LoadedBuild: old}
	if h := runtimeHealth(info); h.NeedsRestart || h.DiskBuild != old {
		t.Fatal("unchanged binary marked outdated")
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("new executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	h := runtimeHealth(info)
	if !h.NeedsRestart || h.LoadedBuild != old || h.DiskBuild == old {
		t.Fatal("atomic replacement relabeled the loaded build")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if h := runtimeHealth(info); h.BuildError == "" || h.LoadedBuild != old {
		t.Fatal("missing installed binary lost the loaded fingerprint")
	}
}

func TestRuntimeTrackingCleanupAndNoCredentialLeak(t *testing.T) {
	store := fixtureStore(t)
	actor, key := register(t, store, "cursor")
	lease, err := store.TrackRuntime("mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	lease.ObserveActor(actor.ID)
	lease.ObserveActor(actor.ID)
	if info := lease.Info(); len(info.Actors) != 1 || info.LoadedBuild == "" {
		t.Fatal("runtime actor/build metadata missing")
	}
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(report)
	if strings.Contains(string(b), key) || strings.Contains(string(b), actor.KeyHash) || strings.Contains(string(b), "key_hash") {
		t.Fatal("doctor exposed credentials")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); lease.ObserveActor(actor.ID) }()
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	lease.ObserveActor("cursor:" + newID())
	files, _ := filepath.Glob(filepath.Join(store.dir, "runtimes", "*.json"))
	if len(files) != 0 {
		t.Fatal("closed runtime record was resurrected")
	}
}

func TestPruneRemovesOnlyExitedRuntimeRecords(t *testing.T) {
	p := selfProcess(t)
	store := fixtureStore(t)
	lease, err := store.TrackRuntime("mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	stale := lease.Info()
	stale.ID = newID()
	stale.Process = &model.ProcessRef{PID: p.PID, Start: "previous-process", Role: "zalki"}
	if err := store.locked(func() error { return writeJSON(filepath.Join(store.dir, "runtimes", stale.ID+".json"), stale) }); err != nil {
		t.Fatal(err)
	}
	report, err := store.Prune(false, nil)
	if err != nil || len(report.Runtimes) != 1 || report.Runtimes[0] != stale.ID {
		t.Fatalf("wrong runtime cleanup: %+v %v", report, err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "runtimes", lease.info.ID+".json")); err != nil {
		t.Fatal("removed a running runtime")
	}
}

func TestCursorResumedPromptReplacesExitedOwnerEvidence(t *testing.T) {
	p := selfProcess(t)
	service := newTestService(t)
	store := service.Store
	v, key := register(t, store, "cursor")
	v.Owner = &model.ProcessRef{PID: p.PID, Start: "old-client-at-reused-pid", Role: "client"}
	v.Retired, v.State, v.RetiredReason = true, "retired", "owner_exited"
	if err := store.locked(func() error { return store.saveSession(v) }); err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"conversation_id": strings.TrimPrefix(v.ID, "cursor:"), "hook_event_name": "beforeSubmitPrompt"})
	var out bytes.Buffer

	if err := service.Hook(t.Context(), "cursor", bytes.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	resumed, err := store.authenticate(v.ID, key)
	if err != nil || resumed.Retired || resumed.RetiredReason != "" || resumed.Generation != v.Generation || processLiveness(resumed.Owner) == "exited" {
		t.Fatalf("actual prompt left stale owner evidence sticky: %+v %v", resumed.Owner, err)
	}
}

func TestHookBuildStatus(t *testing.T) {
	for _, c := range []struct{ hook, disk, want string }{
		{"", "", "unknown"}, {"a", "", "unknown"}, {"", "a", "unknown"},
		{"a", "a", "current"}, {"a", "b", "outdated"},
	} {
		if got := hookBuildStatus(c.hook, c.disk); got != c.want {
			t.Errorf("hookBuildStatus(%q, %q) = %q, want %q", c.hook, c.disk, got, c.want)
		}
	}
}

// agents[].receive is built from an empty session, so for a client whose idle
// wake needs a listener it shows the value without one. A note says so, and
// sessions[].receive keeps the per-session value.
func TestDoctorExplainsReceiveWithoutAListener(t *testing.T) {
	store := fixtureStore(t)
	t.Setenv("PATH", t.TempDir())
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var withNote []string
	for _, note := range report.Notes {
		if strings.Contains(note, "agents[].receive is the value without a listener") {
			withNote = append(withNote, note)
		}
	}
	if len(withNote) != 1 || !strings.HasPrefix(withNote[0], "Cursor: ") {
		t.Fatalf("want one note, for Cursor only: %q", withNote)
	}
	for _, agent := range report.Agents {
		if (agent.Kind == "cursor") != agent.Receive.RequiresListener || (agent.Kind == "cursor" && agent.Receive.IdleWake) {
			t.Fatalf("%s: requires_listener=%v idle_wake=%v", agent.Kind, agent.Receive.RequiresListener, agent.Receive.IdleWake)
		}
	}
}

func TestDoctorSessionsShowTheArmedListenerValue(t *testing.T) {
	store := fixtureStore(t)
	t.Setenv("PATH", t.TempDir())
	armed, _ := register(t, store, "cursor")
	armed.Listener = &model.ListenerLease{ID: newID(), Generation: armed.Generation}
	if err := store.saveSession(armed); err != nil {
		t.Fatal(err)
	}
	idle, _ := register(t, store, "cursor")
	report, err := store.Diagnostics(t.Context())
	if err != nil || len(report.Sessions) != 2 {
		t.Fatal(err, len(report.Sessions))
	}
	for _, session := range report.Sessions {
		if want := session.ID == armed.ID; session.Receive.IdleWake != want {
			t.Fatalf("session %s: idle_wake=%v, want %v (armed %s, other %s)", session.ID, session.Receive.IdleWake, want, armed.ID, idle.ID)
		}
	}
}

// An adapter's doctor check reads the adapter states of its live chats, by kind. A retired chat is
// not listed, the states are copies, and the report never prints them.
func TestDiagnosticReportCarriesTheAdapterStatesOfLiveChats(t *testing.T) {
	store := fixtureStore(t)
	t.Setenv("PATH", t.TempDir())
	live, _ := register(t, store, "cursor")
	gone, _ := register(t, store, "cursor")
	if err := store.Update(gone.ID, model.StateRetired, true); err != nil {
		t.Fatal(err)
	}
	report, err := store.Diagnostics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.session(live.ID)
	if err != nil || len(session.AdapterState) == 0 {
		t.Fatal("the fixture chat has no adapter state", err)
	}
	states := report.AdapterStates["cursor"]
	if len(states) != 1 || !bytes.Equal(states[0], session.AdapterState) {
		t.Fatalf("expected the state of the one live chat, got %q", states)
	}
	states[0][0] = 'X'
	if again, _ := store.session(live.ID); !bytes.Equal(again.AdapterState, session.AdapterState) {
		t.Fatal("the report holds the stored bytes, not a copy")
	}
	if raw, err := json.Marshal(report); err != nil || bytes.Contains(raw, []byte("AdapterStates")) || bytes.Contains(raw, []byte("adapter_states")) {
		t.Fatal("the adapter states are printed", err)
	}
}
