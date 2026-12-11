package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

type DiagnosticReport struct {
	SessionScanComplete bool                      `json:"-"`
	Agents              []AgentDiagnostic         `json:"agents"`
	Runtime             RuntimeInfo               `json:"runtime"`
	Runtimes            []RuntimeInfo             `json:"runtimes"`
	UntrackedProcesses  []model.ProcessRef        `json:"untracked_processes"`
	Sessions            []model.SessionDiagnostic `json:"sessions"`
	Notes               []string                  `json:"notes"`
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
	var sessions []model.Session
	var runtimes []RuntimeInfo
	var unavailable map[string]bool
	err := s.readLocked(func() error {
		var err error
		var issues []sessionIssue
		sessions, issues, err = s.scanSessions()
		report.SessionScanComplete = err == nil && len(issues) == 0
		diagnoseSessionIssues(&report, issues)
		if err != nil {
			return err
		}
		var countErr error
		if report.WaitingMessages, countErr = countWaitingMessages(s, sessions); countErr == nil {
			report.WaitingMessages.Unconfirmed, countErr = countUnconfirmed(s, time.Now())
		}
		if countErr != nil {
			report.Notes = append(report.Notes, "Could not count the messages that wait for a chat.")
		}
		var skipped int
		unavailable = admissionUnavailableView(s, sessions)
		runtimes, skipped, err = s.rawRuntimes()
		if skipped > 0 {
			report.Notes = append(report.Notes, fmt.Sprintf("Skipped %d unsupported runtime records; stop the old clients.", skipped))
		}
		return err
	})
	if err != nil {
		return report, err
	}
	s.nativeNames(sessions)
	if err := s.diagnoseSessions(&report, sessions, unavailable); err != nil {
		return report, err
	}
	diagnoseRuntimes(&report, runtimes)
	return report, nil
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
