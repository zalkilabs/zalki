package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// The doctor checklist: one line per finding. A problem means messaging
// cannot work for a client that is present; a note is advice. The JSON keeps
// every field it had; the list is added as "checks" and "summary".
const (
	checkOK      = "ok"
	checkNote    = "note"
	checkProblem = "problem"
)

type doctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Fix    string `json:"fix,omitempty"`
	// Kind is the client an adapter's check is about, and Reply says that the
	// finding can stop the tools of its chats. Neither is printed.
	Kind  string `json:"-"`
	Reply bool   `json:"-"`
}

type doctorSummary struct {
	OK       int `json:"ok"`
	Notes    int `json:"notes"`
	Problems int `json:"problems"`
}

// The report's notes mix explanations that every report has (they stay in the
// JSON) with findings. Only these two kinds are findings: records that were
// skipped, and process inspection that is not available.
func isFindingNote(note string) bool {
	return strings.HasPrefix(note, "Skipped ") || strings.HasPrefix(note, "OS process inspection unavailable")
}

// doctorFacts is the plain data the core checks read.
type doctorFacts struct {
	report       bus.DiagnosticReport
	recordReason string // "": the installation record is usable
	stateDir     string // the state folder as it is spelled; names the reason of an unsafe record
	background   doctorBackgroundView
	// clientChecks are the lines about the clients' settings and their adapters;
	// they are listed right after the installation record, next to the client lines.
	clientChecks []doctorCheck
	// hosted are the old Zalki servers that a client's background server holds.
	hosted []hostedServers
}

// coreChecks lists the findings that do not belong to one client's adapter.
func coreChecks(f doctorFacts) []doctorCheck {
	var checks []doctorCheck
	found := 0
	for _, client := range f.report.Agents {
		check, present := clientCheck(client)
		checks = append(checks, check)
		if present {
			found++
			if support, ok := supportCheck(client, repliesLimited(f.clientChecks, client.Kind)); ok {
				checks = append(checks, support)
			}
		}
	}
	if found > 0 {
		checks = append(checks, recordCheck(f.recordReason, f.stateDir))
	}
	checks = append(checks, f.clientChecks...)
	for _, name := range f.report.UnusableFolders {
		checks = append(checks, unusableFolderCheck(f.stateDir, name))
	}
	if !f.report.SessionsUnreadable {
		checks = append(checks, sessionChecks(f.report)...)
	}
	checks = append(checks, hostedChecks(f.hosted)...)
	checks = append(checks, runtimeChecks(f.report, f.hosted)...)
	for _, note := range f.report.Notes {
		if isFindingNote(note) {
			checks = append(checks, doctorNoteCheck(note))
		}
	}
	return append(checks, pluginChecks(f.background)...)
}

// anyClientFound says whether a supported client is on this machine.
func anyClientFound(report bus.DiagnosticReport) bool {
	for _, client := range report.Agents {
		if client.Found {
			return true
		}
	}
	return false
}

func clientCheck(client bus.AgentDiagnostic) (doctorCheck, bool) {
	switch {
	case !client.Found:
		return doctorCheck{Name: client.Label + ": not installed, skipped", Status: checkOK}, false
	case client.Compatibility == "version_unavailable":
		return doctorCheck{Name: client.Label + ": found, but its version cannot be read", Status: checkNote, Fix: orDefault(client.RecoveryHint, "check that the client starts with --version")}, true
	case client.Version != "":
		return doctorCheck{Name: fmt.Sprintf("%s: found (version %s)", client.Label, plainText(client.Version)), Status: checkOK}, true
	}
	return doctorCheck{Name: client.Label + ": found", Status: checkOK}, true
}

func recordCheck(reason, stateDir string) doctorCheck {
	switch reason {
	case "":
		return doctorCheck{Name: "Zalki installation found", Status: checkOK}
	case "missing_file":
		return doctorCheck{Name: "Zalki is not set up for the clients above", Status: checkProblem, Fix: "run zalki install, then zalki doctor again"}
	case "unsafe_file":
		if resolved, linked := linkedStatePath(stateDir); linked {
			return doctorCheck{
				Name:   "Zalki's installed files were not checked: " + plainText(stateDir) + " is reached through a symbolic link (real path " + plainText(resolved) + "). Zalki works with it.",
				Status: checkNote,
				Fix:    "To let doctor check them, run zalki uninstall, then zalki install with the real path.",
			}
		}
	}
	return doctorCheck{Name: "Zalki's installation record cannot be used", Status: checkProblem, Fix: "run zalki upgrade, then zalki doctor again"}
}

// unusableFolderCheck names a state folder that Zalki cannot use. The doctor changes nothing there.
func unusableFolderCheck(stateDir, name string) doctorCheck {
	return doctorCheck{Name: "Zalki cannot use this folder: " + plainText(filepath.Join(stateDir, name)), Status: checkProblem,
		Fix: "it must be a real folder (not a file or a link) that you can read, write and open and others cannot; correct it, then run zalki doctor again"}
}

func sessionChecks(report bus.DiagnosticReport) []doctorCheck {
	var live, exited, outdated int
	for _, s := range report.Sessions {
		if s.Retired {
			continue
		}
		live++
		if s.Liveness == model.LivenessExited {
			exited++
		}
		if s.HookBuildStatus == "outdated" {
			outdated++
		}
	}
	checks := []doctorCheck{{Name: sessionsLine(live), Status: checkOK, Fix: noSessionsNext(live)}}
	checks = append(checks, listenerChecks(report)...)
	if exited > 0 {
		checks = append(checks, doctorCheck{Name: countOf(exited, "session has", "sessions have") + " exited", Status: checkNote, Fix: "run zalki prune"})
	}
	if outdated > 0 {
		checks = append(checks, doctorCheck{Name: countOf(outdated, "session runs", "sessions run") + " an older Zalki build", Status: checkNote, Fix: "restart those client sessions"})
	}
	return append(checks, waitingChecks(report.WaitingMessages)...)
}

// listenerChecks groups live sessions that need the same recovery action.
func listenerChecks(report bus.DiagnosticReport) []doctorCheck {
	groups := groupListenerChecks(report.Sessions)
	groupsPerKind := make(map[string]int)
	for _, group := range groups {
		groupsPerKind[group.kind]++
	}
	labels := make(map[string]string)
	for _, client := range report.Agents {
		if client.Label != "" {
			labels[client.Kind] = client.Label
		}
	}
	checks := make([]doctorCheck, 0, len(groups))
	for _, group := range groups {
		label := orDefault(labels[group.kind], group.kind)
		if groupsPerKind[group.kind] > 1 {
			label += " (" + strings.Join(group.sessions, ", ") + ")"
		}
		name := label + ": " + countOf(len(group.sessions), "session has", "sessions have") + " no running listener, so an idle chat is not woken"
		checks = append(checks, doctorCheck{Name: name, Status: checkNote, Fix: group.fix})
	}
	return checks
}

type listenerCheckGroup struct {
	kind, fix string
	sessions  []string
}

func groupListenerChecks(sessions []model.SessionDiagnostic) []listenerCheckGroup {
	type key struct{ kind, fix string }
	index := make(map[key]int)
	var groups []listenerCheckGroup
	for _, s := range sessions {
		if s.Retired || s.Liveness == model.LivenessExited {
			continue
		}
		switch s.ListenerHealth {
		case "stale", "not_armed", "legacy_running", "setup_incomplete":
		default:
			continue
		}
		fix := orDefault(plainText(s.RecoveryHint), "see the recovery hint of each session in zalki doctor --json")
		k := key{s.Kind, fix}
		i, exists := index[k]
		if !exists {
			i = len(groups)
			index[k] = i
			groups = append(groups, listenerCheckGroup{kind: s.Kind, fix: fix})
		}
		groups[i].sessions = append(groups[i].sessions, plainText(s.ID))
	}
	return groups
}

// noSessionsNext is the step after a setup with no session: the user is between
// "installed" and "first message".
func noSessionsNext(live int) string {
	if live == 0 {
		return "start a new session in a client, then run zalki doctor again"
	}
	return ""
}

func sessionsLine(live int) string {
	if live == 0 {
		return "No sessions are registered yet"
	}
	return "Sessions: " + countOf(live, "registered", "registered")
}

// runtimeChecks leaves out the servers that hostedChecks already names:
// restarting a client session does not restart those.
func runtimeChecks(report bus.DiagnosticReport, hosted []hostedServers) []doctorCheck {
	named := map[int]bool{} // under a confirmed background server, with its own note
	for _, group := range hosted {
		if group.server.PID == 0 {
			continue
		}
		for _, r := range group.runtimes {
			named[r.PID] = true
		}
	}
	stale := 0
	for _, r := range report.Runtimes {
		if r.NeedsRestart && !named[r.PID] {
			stale++
		}
	}
	if stale == 0 {
		return nil
	}
	return []doctorCheck{{Name: countOf(stale, "running Zalki process uses", "running Zalki processes use") + " an older build", Status: checkNote, Fix: "restart the client sessions that started them"}}
}

func pluginChecks(background doctorBackgroundView) []doctorCheck {
	var checks []doctorCheck
	if background.EnabledPlugins < 0 {
		checks = append(checks, doctorCheck{Name: "Plugin records cannot be read", Status: checkNote, Fix: "run zalki plugins list"})
	} else {
		checks = append(checks, doctorCheck{Name: "Plugins: " + countOf(background.EnabledPlugins, "enabled", "enabled"), Status: checkOK})
	}
	for _, note := range background.Notes {
		checks = append(checks, doctorNoteCheck(note))
	}
	return checks
}

// doctorNoteCheck shows the next step for notes that already carry instructions.
func doctorNoteCheck(note string) doctorCheck {
	check := doctorCheck{Name: plainText(note), Status: checkNote}
	switch {
	case strings.HasPrefix(note, "Skipped ") && strings.HasSuffix(note, " unsupported runtime records; stop the old clients."):
		check.Fix = "stop the old clients"
	case strings.HasPrefix(note, noteNotifyUnreadableStart):
		check.Fix = fixNotifyUnreadable
	case note == noteBrewUninstall:
		check.Fix = "run zalki uninstall"
	case note == loginItemDisabledLine:
		check.Fix = "check System Settings > General > Login Items & Extensions > Allow in the Background"
	case strings.HasPrefix(note, "To resume notifications, reset them offline, "):
		check.Fix = "follow the offline reset steps above if you want to resume notifications"
	case strings.HasPrefix(note, "plugin ") && strings.HasSuffix(note, ". If it is not yours to keep, move it out of the data folder"):
		check.Fix = "if it is not yours to keep, move it out of the data folder"
	}
	return check
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// adapterChecks turns an adapter's checks into doctor lines. A status that is
// not ok or note is shown as a problem: a typo must never hide a finding.
func adapterChecks(checks []agent.Check) []doctorCheck {
	out := make([]doctorCheck, 0, len(checks))
	for _, c := range checks {
		status := c.Status
		if status != checkOK && status != checkNote {
			status = checkProblem
		}
		out = append(out, doctorCheck{Name: plainText(c.Name), Status: status, Fix: plainText(c.Fix), Reply: c.Reply})
	}
	return out
}

func summarize(checks []doctorCheck) doctorSummary {
	var s doctorSummary
	for _, c := range checks {
		switch c.Status {
		case checkOK:
			s.OK++
		case checkNote:
			s.Notes++
		default:
			s.Problems++
		}
	}
	return s
}

// wakeLimitCheck shows the limits on how often a message may wake an idle chat.
// They are settings, not findings, so the line is always fine.
func wakeLimitCheck(perPair, perReceiver int) doctorCheck {
	limit := func(n int, scope string) string {
		if n == 0 {
			return "no limit " + scope
		}
		return fmt.Sprintf("%d per hour %s", n, scope)
	}
	if perPair == 0 && perReceiver == 0 {
		return doctorCheck{Name: "Wake limits: off", Status: checkOK}
	}
	return doctorCheck{Name: "Wake limits: " + limit(perPair, "from one sender") + ", " + limit(perReceiver, "from all senders"), Status: checkOK}
}

// foreignHooksWindow is how long a refused call is shown by doctor after its last time. It is a
// display window, not a limit the user can set.
const foreignHooksWindow = 30 * 24 * time.Hour

// foreignHooksChecks says, for each client whose hooks another program ran, one plain line. It
// is a note, not a problem: Zalki ignored the calls and nothing broke. A record whose last call
// is older than the window is not shown. The line never names the other program, with one
// exception: Grok Build runs the Claude Code hooks it finds, so when Grok Build is offered the
// Claude line says that this is expected.
func foreignHooksChecks(records []bus.ForeignHooks, now time.Time, grokOffered bool) []doctorCheck {
	var checks []doctorCheck
	for _, record := range records {
		last, err := time.Parse(time.RFC3339, record.Last)
		if err != nil || now.Sub(last) > foreignHooksWindow || record.Count <= 0 {
			continue
		}
		times := "times"
		if record.Count == 1 {
			times = "time"
		}
		if grokOffered && record.Kind == "claude" {
			calls := "calls"
			if record.Count == 1 {
				calls = "call"
			}
			checks = append(checks, doctorCheck{
				Name:   fmt.Sprintf("Zalki ignored %d Claude Code hook %s from another program (last: %s). This is expected when Grok Build runs those hooks. Zalki uses separate hooks for Grok Build.", record.Count, calls, last.Local().Format("2006-01-02 15:04")),
				Status: checkNote,
				Fix:    "Nothing needs to be done, unless you expected that program to be Claude Code.",
				Kind:   record.Kind,
			})
			continue
		}
		if record.Kind == "grok" && onlyNotListed(record.Checks) {
			checks = append(checks, doctorCheck{
				Name:   fmt.Sprintf("Grok Build ran its start hook %d %s for a chat that the client did not list as open yet (last: %s). Zalki did not register that start.", record.Count, times, last.Local().Format("2006-01-02 15:04")),
				Status: checkNote,
				Fix:    "Nothing needs to be done: a chat the client lists is registered at its first prompt. If a chat is still missing in zalki list, type a prompt in it.",
				Kind:   record.Kind,
			})
			continue
		}
		checks = append(checks, doctorCheck{
			Name:   fmt.Sprintf("Another program ran the %s hooks at least %d %s (last: %s). Zalki ignored it.", plainText(record.Label), record.Count, times, last.Local().Format("2006-01-02 15:04")),
			Status: checkNote,
			Fix:    fmt.Sprintf("Nothing needs to be done, unless you expected that program to be %s.", plainText(record.Label)),
			Kind:   record.Kind,
		})
	}
	return checks
}

// onlyNotListed says that every refused call of a record was a start that the client did not list as
// open (the word of the Grok Build adapter), so the record does not show another program.
func onlyNotListed(checks map[string]int) bool {
	return len(checks) == 1 && checks["not_listed"] > 0
}

// linkedStatePath says whether the state folder is reached through a symbolic link, and its real
// path. The doctor does not read the installation record through a link, because the spelling of a
// path can change the keys that clients store; the link itself does not stop Zalki from working.
func linkedStatePath(stateDir string) (resolved string, linked bool) {
	if stateDir == "" {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(stateDir)
	return resolved, err == nil && resolved != stateDir
}

// waitingChecks names the messages that wait for a hook of a chat that cannot read them now.
func waitingChecks(counts bus.WaitingMessageCounts) []doctorCheck {
	var checks []doctorCheck
	if counts.Closed > 0 {
		checks = append(checks, doctorCheck{Name: countOf(counts.Closed, "message waits", "messages wait") + " for a closed chat", Status: checkNote, Fix: "resume that chat"})
	}
	if counts.Earlier > 0 {
		checks = append(checks, doctorCheck{Name: countOf(counts.Earlier, "message waits", "messages wait") + " for an earlier start of a chat", Status: checkNote, Fix: "run zalki prune"})
	}
	if counts.Unconfirmed > 0 {
		checks = append(checks, doctorCheck{Name: countOf(counts.Unconfirmed, "message", "messages") + " could not be confirmed", Status: checkNote, Fix: "run zalki prune"})
	}
	return checks
}
