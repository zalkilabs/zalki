package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

type DiagnosticReport struct {
	SessionScanComplete bool `json:"-"`
	// SessionsUnreadable says that the session records could not be read. The report then names no
	// sessions. UnusableFolders names the state folders that the doctor command shows as problems.
	SessionsUnreadable bool                      `json:"-"`
	UnusableFolders    []string                  `json:"-"`
	Agents             []AgentDiagnostic         `json:"agents"`
	Runtime            RuntimeInfo               `json:"runtime"`
	Runtimes           []RuntimeInfo             `json:"runtimes"`
	UntrackedProcesses []model.ProcessRef        `json:"untracked_processes"`
	Sessions           []model.SessionDiagnostic `json:"sessions"`
	Notes              []string                  `json:"notes"`
	// AdapterStates holds, for each client kind, the adapter states of its chats that are not retired
	// and whose owner is not known to have exited. It is read by the adapters' own doctor checks, never printed.
	AdapterStates map[string][]json.RawMessage `json:"-"`
	// ForeignHooks lists the adapter kinds whose hooks another program ran (see foreign_record.go).
	ForeignHooks []ForeignHooks `json:"foreign_hooks"`
	// WaitingMessages counts the messages that wait for a hook of a chat that cannot read them now.
	// Doctor reads it; it is never printed as JSON.
	WaitingMessages WaitingMessageCounts `json:"-"`
}

// WaitingMessageCounts splits the hook-pending messages that no hook can read now: those for a
// closed chat (its record is retired and kept its generation), and those from
// an earlier registration of a chat with a current record (a prune settles them).
// Unconfirmed counts the open attempts that a prune settles as unknown (see settleUnconfirmed).
type WaitingMessageCounts struct {
	Closed, Earlier, Unconfirmed int
}

type AgentDiagnostic struct {
	Version       string                    `json:"installed_version,omitempty"`
	Compatibility string                    `json:"compatibility"`
	RecoveryHint  string                    `json:"recovery_hint,omitempty"`
	Kind          string                    `json:"kind"`
	Label         string                    `json:"label"`
	Binary        string                    `json:"binary,omitempty"`
	Found         bool                      `json:"found"`
	Receive       model.ReceiveCapabilities `json:"receive"`
	// Wake says whether an idle chat of the client without a session can be woken now.
	Wake model.WakeState `json:"wake"`
}

func (s Store) Diagnostics(ctx context.Context) (DiagnosticReport, error) {
	report := DiagnosticReport{Runtime: currentRuntimeInfo(), Runtimes: []RuntimeInfo{},
		UntrackedProcesses: []model.ProcessRef{}, Sessions: []model.SessionDiagnostic{}, ForeignHooks: s.ForeignHooks(), Notes: []string{
			"Process liveness does not establish an attached terminal.",
			"Untracked processes have an unknown loaded build; they may predate runtime tracking.",
		}}
	s.diagnoseAgents(ctx, &report)
	sessions, runtimes, unavailable, err := readDiagnosticRecords(s, &report)
	if err != nil {
		return report, err
	}
	s.nativeNames(sessions)
	if err := s.diagnoseSessions(&report, sessions, unavailable); err != nil {
		return report, err
	}
	// Without the runtime records every Zalki process would look untracked.
	if !slices.Contains(report.UnusableFolders, "runtimes") {
		diagnoseRuntimes(&report, runtimes)
	}
	return report, nil
}

// readDiagnosticRecords reads the session and runtime records. A state folder that cannot be used
// does not end the report: it is named, and only what it holds is left out.
func readDiagnosticRecords(s Store, report *DiagnosticReport) (sessions []model.Session, runtimes []RuntimeInfo, unavailable map[string]bool, err error) {
	report.UnusableFolders = unusableStateFolders(s.dir)
	unusable := func(name string) bool { return slices.Contains(report.UnusableFolders, name) }
	sessionsUnknown := func() {
		report.SessionScanComplete, report.SessionsUnreadable = false, true
		sessions = nil
	}
	readSessions := func() {
		// A "sessions" path that is not a private folder is not read at all.
		if unusable(sessionsDir) && fsutil.CheckPrivateDir(filepath.Join(s.dir, sessionsDir)) != nil {
			sessionsUnknown()
			return
		}
		var issues []sessionIssue
		var scanErr error
		sessions, issues, scanErr = s.scanSessions()
		report.SessionScanComplete = scanErr == nil && len(issues) == 0
		diagnoseSessionIssues(report, issues)
		if scanErr != nil {
			s.logEvent(slog.LevelWarn, "doctor.sessions_unreadable", eventData{Err: scanErr})
			sessionsUnknown()
			if !unusable(sessionsDir) {
				report.UnusableFolders = append(report.UnusableFolders, sessionsDir)
			}
		}
	}
	held := false
	err = s.readLocked(func() error {
		held = true
		readSessions()
		if !report.SessionsUnreadable {
			countDiagnosticMessages(s, report, sessions)
			unavailable = admissionUnavailableView(s, sessions)
		}
		var runtimeErr error
		runtimes, runtimeErr = readDiagnosticRuntimes(s, report)
		return runtimeErr
	})
	// Some folders, when Zalki cannot use them, refuse the journal lock itself.
	// Only the session and runtime records are read in that fallback.
	if err != nil && !held && len(report.UnusableFolders) > 0 {
		readSessions()
		runtimes, err = readDiagnosticRuntimes(s, report)
	}
	return sessions, runtimes, unavailable, err
}

func readDiagnosticRuntimes(s Store, report *DiagnosticReport) ([]RuntimeInfo, error) {
	const folder = "runtimes"
	if slices.Contains(report.UnusableFolders, folder) {
		return nil, nil
	}
	runtimes, skipped, err := s.rawRuntimes()
	var denied *os.PathError
	if errors.Is(err, os.ErrPermission) && errors.As(err, &denied) && denied.Path == filepath.Join(s.dir, folder) {
		report.UnusableFolders = append(report.UnusableFolders, folder)
		return nil, nil
	}
	if skipped > 0 {
		report.Notes = append(report.Notes, fmt.Sprintf("Skipped %d unsupported runtime records; stop the old clients.", skipped))
	}
	return runtimes, err
}

func countDiagnosticMessages(s Store, report *DiagnosticReport, sessions []model.Session) {
	var err error
	if report.WaitingMessages, err = countWaitingMessages(s, sessions); err == nil {
		report.WaitingMessages.Unconfirmed, err = countUnconfirmed(s, time.Now())
	}
	if err != nil {
		report.Notes = append(report.Notes, "Could not count the messages that wait for a chat.")
	}
}

// diagnoseAgents reports each registered client's executable and compatibility.
func (s Store) diagnoseAgents(ctx context.Context, report *DiagnosticReport) {
	for _, kind := range s.registry.Kinds() {
		adapter, _ := s.registry.Lookup(kind)
		d := adapter.Descriptor()
		diagnoseNativeProfile(report, adapter)
		binary, err := exec.LookPath(d.Executable)
		receive := adapter.ReceiveCapabilities(model.Session{})
		diagnostic := AgentDiagnostic{Kind: kind, Label: d.Label, Binary: binary, Found: err == nil, Receive: receive, Wake: wakeState(receive)}
		annotateClientCompatibility(ctx, &diagnostic)
		report.Agents = append(report.Agents, diagnostic)
		report.Notes = append(report.Notes, d.Notes...)
		if diagnostic.Receive.RequiresListener {
			report.Notes = append(report.Notes, d.Label+": agents[].receive is the value without a listener. A session with an armed listener can wake an idle chat by itself; sessions[].receive shows each session.")
		}
	}
}

func (s Store) diagnoseSessions(report *DiagnosticReport, sessions []model.Session, unavailable map[string]bool) error {
	for _, v := range sessions {
		d := model.SessionDiagnostic{ID: v.ID, Kind: v.Kind, Name: v.Name, State: v.State, Retired: v.Retired,
			RetiredReason: v.RetiredReason, Liveness: s.sessionLiveness(v), Owner: v.Owner,
			UpdatedAt: v.UpdatedAt, HookBuild: v.HookBuild, HookBuildStatus: hookBuildStatus(v.HookBuild, report.Runtime.DiskBuild)}
		adapter, err := s.registry.Lookup(v.Kind)
		if err != nil {
			return err
		}
		if health, ok := adapter.(agent.HealthAdapter); ok {
			d.TransportHealth, d.ListenerHealth = health.Health(hookRuntime{store: s}, v)
			// A stale lease can remain in the record until its helper finishes
			// closing. Show the adapter's fallback delivery during that interval.
			if d.ListenerHealth == string(model.ListenerStale) {
				v.Listener = nil
			}
		} else {
			d.TransportHealth = "unknown"
		}
		d.Receive = adapter.ReceiveCapabilities(v)
		d.RecoveryHint = recoveryHint(d, adapter)
		if unavailable[v.ID] && !v.Retired {
			d.RecoveryHint = "Use a Zalki tool in that chat, then retry."
		}
		report.Sessions = append(report.Sessions, d)
		if !v.Retired && d.Liveness != model.LivenessExited && len(v.AdapterState) > 0 {
			if report.AdapterStates == nil {
				report.AdapterStates = map[string][]json.RawMessage{}
			}
			report.AdapterStates[v.Kind] = append(report.AdapterStates[v.Kind], append(json.RawMessage(nil), v.AdapterState...))
		}
	}
	return nil
}

// hookBuildStatus compares a session's hook build with this binary on disk.
func hookBuildStatus(hookBuild, diskBuild string) string {
	switch {
	case hookBuild == "" || diskBuild == "":
		return "unknown"
	case hookBuild != diskBuild:
		return "outdated"
	default:
		return "current"
	}
}

// diagnoseRuntimes lists live tracked Zalki processes, then any other running
// zalki process as untracked.
func diagnoseRuntimes(report *DiagnosticReport, runtimes []RuntimeInfo) {
	tracked := map[int]bool{}
	for _, v := range runtimes {
		info := runtimeHealth(v)
		if info.ProcessLiveness == "exited" {
			continue
		}
		tracked[info.PID] = true
		report.Runtimes = append(report.Runtimes, info)
	}
	if processes, err := procwatch.Named("zalki"); err == nil {
		for _, p := range processes {
			if p.PID != os.Getpid() && !tracked[p.PID] {
				report.UntrackedProcesses = append(report.UntrackedProcesses, model.ProcessRef{PID: p.PID, Start: p.Start, Role: "untracked_zalki"})
				tracked[p.PID] = true
			}
		}
	} else {
		report.Notes = append(report.Notes, "OS process inspection unavailable: "+err.Error())
	}
	sort.Slice(report.UntrackedProcesses, func(i, j int) bool { return report.UntrackedProcesses[i].PID < report.UntrackedProcesses[j].PID })
}
