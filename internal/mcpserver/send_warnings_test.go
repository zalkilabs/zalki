package mcpserver

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

var testLimits = bus.SessionLimits{BusyStaleAfter: bus.DefaultBusyStaleAfter, InactiveWarningAfter: bus.DefaultInactiveWarningAfter}

func TestInactiveReceiverWarningStartsAtFourHours(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	row := func(age time.Duration) bus.AgentInfo {
		return bus.AgentInfo{ID: "codex:one", Name: "reviewer", UpdatedAt: now.Add(-age).Format(time.RFC3339)}
	}
	if got := sendWarnings([]bus.AgentInfo{row(4*time.Hour - time.Second)}, "codex:one", now, testLimits); len(got) != 0 {
		t.Fatalf("just under 4 hours warned: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(4 * time.Hour)}, "codex:one", now, testLimits); len(got) != 1 {
		t.Fatalf("exactly 4 hours did not warn: %v", got)
	}
	got := sendWarnings([]bus.AgentInfo{row(10*time.Hour + 5*time.Minute)}, "codex:one", now, testLimits)
	if len(got) != 1 || !strings.HasPrefix(got[0], "reviewer has had no activity since 2026-11-28T") || !strings.HasSuffix(got[0], " (10 h 5 min). Zalki cannot tell if it is open.") {
		t.Fatalf("warnings = %v", got)
	}
	unnamed := bus.AgentInfo{ID: "codex:one", UpdatedAt: now.Add(-5 * time.Hour).Format(time.RFC3339)}
	if got := sendWarnings([]bus.AgentInfo{unnamed}, "codex:one", now, testLimits); len(got) != 1 || !strings.HasPrefix(got[0], "codex:one has had no activity") {
		t.Fatalf("a session without a name is named by its ID: %v", got)
	}
	open := bus.AgentInfo{ID: "claude:open", Name: "lead", UpdatedAt: now.Add(-100 * time.Hour).Format(time.RFC3339), Liveness: model.LivenessAlive}
	if got := sendWarnings([]bus.AgentInfo{open}, "claude:open", now, testLimits); got != nil {
		t.Fatalf("a session known to be open warned about its quiet time: %v", got)
	}
	if got := sendWarnings(nil, "codex:one", now, testLimits); got != nil {
		t.Fatalf("no discovery rows warned: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(9 * time.Hour)}, "codex:other", now, testLimits); got != nil {
		t.Fatalf("another receiver warned: %v", got)
	}
}

// The warning time is the configured one, not a fixed four hours.
func TestInactiveReceiverWarningUsesTheConfiguredTime(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	row := bus.AgentInfo{ID: "codex:one", Name: "reviewer", UpdatedAt: now.Add(-90 * time.Minute).Format(time.RFC3339)}
	if got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now, bus.SessionLimits{InactiveWarningAfter: time.Hour}); len(got) != 1 {
		t.Fatalf("a one-hour limit did not warn after 90 minutes: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now, bus.SessionLimits{InactiveWarningAfter: 2 * time.Hour}); len(got) != 0 {
		t.Fatalf("a two-hour limit warned after 90 minutes: %v", got)
	}
}

func TestHeldQueueWarningNeedsTwoMessagesAndReplacesTheInactiveOne(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	old := now.Add(-9 * time.Hour).Format(time.RFC3339)
	row := bus.AgentInfo{ID: "codex:one", Name: "reviewer", UpdatedAt: old, State: model.StateApproval, ApprovalSince: old, ApprovalHeld: 1}
	if got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now, testLimits); got != nil {
		t.Fatalf("one held message and a waiting session warned: %v", got)
	}
	row.ApprovalHeld = 5
	unreadable := row
	unreadable.ApprovalSince = ""
	if got := sendWarnings([]bus.AgentInfo{unreadable}, "codex:one", now, testLimits); got != nil {
		t.Fatalf("a queue with no known start warned: %v", got)
	}
	got := sendWarnings([]bus.AgentInfo{row}, "codex:one", now, testLimits)
	if len(got) != 1 || !strings.HasPrefix(got[0], "5 messages are held for reviewer's permission prompt, the oldest since 2026-11-28T") || !strings.HasSuffix(got[0], ". Its owner has to answer the prompt.") {
		t.Fatalf("warnings = %v", got)
	}
}

func TestSameNameWarningListsOnlyOtherLiveSessions(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	fresh := now.Format(time.RFC3339)
	rows := []bus.AgentInfo{
		{ID: "codex:one", Name: "reviewer", UpdatedAt: fresh},
		{ID: "claude:two", Name: "reviewer", UpdatedAt: fresh},
		{ID: "claude:retired", Name: "reviewer", UpdatedAt: fresh, State: model.StateRetired},
		{ID: "claude:gone", Name: "reviewer", UpdatedAt: fresh, Liveness: model.LivenessExited},
		{ID: "claude:other", Name: "writer", UpdatedAt: fresh},
	}
	got := sendWarnings(rows, "codex:one", now, testLimits)
	if len(got) != 1 || got[0] != "1 other live session(s) have the name reviewer: claude:two." {
		t.Fatalf("warnings = %v", got)
	}
	if got := sendWarnings(rows, "claude:other", now, testLimits); got != nil {
		t.Fatalf("a unique name warned: %v", got)
	}
}

func TestSendResultShowsTheHeldQueueAndTheFullQueueErrorInLocalTime(t *testing.T) {
	for _, variable := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CURSOR_CONFIG_DIR"} {
		t.Setenv(variable, t.TempDir())
	}
	service := newTestService(t)
	store := service.Store
	from, key, to, _ := registerPair(t, store, "cursor", "00000000-0000-4000-8000-000000000031", "codex", "00000000-0000-4000-8000-000000000032")
	if err := store.Update(to.ID, model.StateApproval, false); err != nil {
		t.Fatal(err)
	}
	client, ctx := testClient(t, service)
	send := func(body string) (*mcp.CallToolResult, Output[DeliveryReceipt]) {
		t.Helper()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"actor": from.ID, "capability": key, "to": to.ID, "body": body}})
		if err != nil {
			t.Fatal(err)
		}
		var output Output[DeliveryReceipt]
		encoded, _ := json.Marshal(result.StructuredContent)
		_ = json.Unmarshal(encoded, &output)
		return result, output
	}
	if _, first := send("one"); len(first.Data.Warnings) != 0 {
		t.Fatalf("the first held message warned: %v", first.Data.Warnings)
	}
	_, second := send("two")
	if len(second.Data.Warnings) != 1 || !strings.HasPrefix(second.Data.Warnings[0], "2 messages are held for "+to.ID+"'s permission prompt, the oldest since ") {
		t.Fatalf("second held message warnings = %v", second.Data.Warnings)
	}
	var last *mcp.CallToolResult
	for i := 0; i < 7; i++ {
		last, _ = send("more")
	}
	if !last.IsError {
		t.Fatal("the ninth message was not refused")
	}
	text := last.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "too many messages (8) are waiting for "+to.ID+"'s permission prompt (since 20") || !strings.Contains(text, "+02:00). Ask its owner") || !strings.Contains(text, "Ask its owner to answer the prompt") {
		t.Fatalf("full queue error: %s", text)
	}
}

func TestFullQueueTimeIsLocalOnlyForTheMCPText(t *testing.T) {
	err := model.NewError(model.CodeUnavailable, "too many messages (8) are waiting for x's permission prompt (since 2026-11-01T10:00:02.5Z). Ask its owner.")
	want := "unavailable: too many messages (8) are waiting for x's permission prompt (since 2026-11-01T12:00:02.5+02:00). Ask its owner."
	if got := localErrorText(err); got != want {
		t.Fatalf("text = %q, want %q", got, want)
	}
	other := model.NewError(model.CodeInvalidInput, "(since 2026-11-01T10:00:02Z)")
	if got := localErrorText(other); got != other.Error() {
		t.Fatalf("another error changed: %q", got)
	}
}

// rowsBus is a fake bus whose discovery returns fixed rows.
type rowsBus struct {
	*fakeBus
	rows []bus.AgentInfo
}

func (r rowsBus) DiscoverWithWarnings(string, string) ([]bus.AgentInfo, int, error) {
	return r.rows, 0, nil
}

func TestWarningsComeOnlyWithASentMessage(t *testing.T) {
	old := time.Now().Add(-6 * time.Hour).UTC().Format(time.RFC3339)
	service := rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{{ID: "codex:one", Name: "reviewer", UpdatedAt: old}}}
	sent, err := sentReceipt(service, toolArgs{})(model.Message{ID: "m", To: "codex:one"}, nil)
	if err != nil || sent.ToName != "reviewer" || len(sent.Warnings) != 1 {
		t.Fatalf("sent = %+v %v", sent, err)
	}
	failed, err := sentReceipt(service, toolArgs{})(model.Message{ID: "m", To: "codex:one"}, errors.New("refused"))
	if err == nil || len(failed.Warnings) != 0 {
		t.Fatalf("a refused send carried warnings: %+v %v", failed, err)
	}
}

// A busy session with no hook for longer than the limit may be idle (an
// interrupted turn, an API error). The send note says so and what then happens;
// the stored state is not changed, and delivery does not depend on it.
func TestStaleBusyReceiverNote(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	wake := true
	row := func(age time.Duration, state model.SessionState) bus.AgentInfo {
		return bus.AgentInfo{ID: "claude:one", Name: "worker", State: state, IdleWake: &wake, UpdatedAt: now.Add(-age).Format(time.RFC3339)}
	}
	message := model.Message{To: "claude:one", BusyDelivery: model.DeliveryBetweenTools}
	const busyNote = "Target busy; delivery between tool calls."
	limits := bus.SessionLimits{BusyStaleAfter: 30 * time.Minute, InactiveWarningAfter: 4 * time.Hour}
	for _, test := range []struct {
		name   string
		rows   []bus.AgentInfo
		limits bus.SessionLimits
		want   string
	}{
		{"just under the limit", []bus.AgentInfo{row(30*time.Minute-time.Second, model.StateBusy)}, limits, busyNote},
		{"at the limit", []bus.AgentInfo{row(30*time.Minute, model.StateBusy)}, limits, "worker shows busy, but has had no activity since "},
		{"limit off", []bus.AgentInfo{row(9*time.Hour, model.StateBusy)}, bus.SessionLimits{InactiveWarningAfter: 4 * time.Hour}, busyNote},
		{"a ready session", []bus.AgentInfo{row(9*time.Hour, model.StateReady)}, limits, busyNote},
		{"no row", nil, limits, busyNote},
	} {
		got := staleBusyReceiptNote(test.rows, message, busyNote, now, test.limits)
		if !strings.HasPrefix(got, test.want) {
			t.Errorf("%s: note %q, want it to start with %q", test.name, got, test.want)
		}
	}
	if got := staleBusyReceiptNote([]bus.AgentInfo{row(5*time.Hour, model.StateBusy)}, model.Message{To: "claude:one"}, "", now, limits); got != "" {
		t.Fatalf("a message that was not delivered to a busy target got the note %q", got)
	}
	// The stale note replaces the inactive warning: one sentence, not two.
	if got := sendWarnings([]bus.AgentInfo{row(5*time.Hour, model.StateBusy)}, "claude:one", now, limits); len(got) != 0 {
		t.Fatalf("a stale busy session also got the inactive warning: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(5*time.Hour, model.StateBusy)}, "claude:one", now, bus.SessionLimits{InactiveWarningAfter: 4 * time.Hour}); len(got) != 1 {
		t.Fatalf("with the stale limit off the inactive warning stays: %v", got)
	}
	if got := sendWarnings([]bus.AgentInfo{row(5*time.Hour, model.StateReady)}, "claude:one", now, bus.SessionLimits{BusyStaleAfter: limits.BusyStaleAfter}); len(got) != 0 {
		t.Fatalf("the inactive warning is off at zero: %v", got)
	}
}

func TestStaleBusyReceiverNoteIdleWake(t *testing.T) {
	now := time.Date(2026, 11, 28, 18, 0, 0, 0, time.UTC)
	updated := now.Add(-5*time.Hour - 3*time.Minute)
	message := model.Message{To: "claude:one", BusyDelivery: model.DeliveryBetweenTools}
	limits := bus.SessionLimits{BusyStaleAfter: 30 * time.Minute}
	wake, noWake := true, false
	intro := "worker shows busy, but has had no activity since " +
		updated.Local().Format(time.RFC3339) + " (5 h 3 min), so it may be idle. "
	const nextStep = " If it is in a long tool call, it gets the message at its next step."
	for _, test := range []struct {
		name     string
		idleWake *bool
		idle     string
	}{
		{"omitted", nil, "If it is idle, its client starts a new turn with the message."},
		{"false", &noWake, "If it is idle, it reads the message at its next prompt."},
		{"true", &wake, "If it is idle, its client starts a new turn with the message."},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := bus.AgentInfo{ID: message.To, Name: "worker", State: model.StateBusy,
				IdleWake: test.idleWake, UpdatedAt: updated.Format(time.RFC3339)}
			got := staleBusyReceiptNote([]bus.AgentInfo{row}, message, "Target busy; delivery between tool calls.", now, limits)
			if want := intro + test.idle + nextStep; got != want {
				t.Fatalf("stale busy note = %q, want %q", got, want)
			}
		})
	}
}

// limitsBus is a fake bus with its own session limits.
type limitsBus struct {
	rowsBus
	limits bus.SessionLimits
}

func (l limitsBus) SessionLimits() bus.SessionLimits { return l.limits }

// The send result of a message to a busy session that shows no hook for hours
// says that it may be idle, instead of "Target busy". A recent busy session
// keeps the plain note; the message is delivered in both cases.
func TestSendResultSaysABusyReceiverMayBeIdle(t *testing.T) {
	wake := true
	at := func(age time.Duration) string { return time.Now().Add(-age).UTC().Format(time.RFC3339) }
	message := model.Message{ID: "m", To: "claude:one", Status: model.StatusTransportWritten, BusyDelivery: model.DeliveryBetweenTools}
	for _, test := range []struct {
		name, updated, wantStart string
	}{
		{"hours old", at(5 * time.Hour), "reviewer shows busy, but has had no activity since "},
		{"recent", at(2 * time.Minute), "Target busy; delivery between tool calls."},
	} {
		service := rowsBus{fakeBus: &fakeBus{}, rows: []bus.AgentInfo{{ID: "claude:one", Name: "reviewer", State: model.StateBusy, IdleWake: &wake, UpdatedAt: test.updated}}}
		sent, err := sentReceipt(service, toolArgs{})(message, nil)
		if err != nil || !strings.HasPrefix(sent.Note, test.wantStart) || sent.State != stateDelivered {
			t.Errorf("%s: note %q state %q err %v", test.name, sent.Note, sent.State, err)
		}
	}
}

// The send result uses the limits of the service, not fixed ones.
func TestSendResultUsesTheLimitsOfTheService(t *testing.T) {
	wake := true
	rows := []bus.AgentInfo{{ID: "claude:one", Name: "reviewer", State: model.StateBusy, IdleWake: &wake, UpdatedAt: time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)}}
	message := model.Message{ID: "m", To: "claude:one", Status: model.StatusTransportWritten, BusyDelivery: model.DeliveryBetweenTools}
	short := limitsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}, limits: bus.SessionLimits{BusyStaleAfter: time.Minute}}
	if sent, _ := sentReceipt(short, toolArgs{})(message, nil); !strings.HasPrefix(sent.Note, "reviewer shows busy, but") {
		t.Fatalf("a one-minute limit: note %q", sent.Note)
	}
	off := limitsBus{rowsBus: rowsBus{fakeBus: &fakeBus{}, rows: rows}}
	if sent, _ := sentReceipt(off, toolArgs{})(message, nil); sent.Note != "Target busy; delivery between tool calls." {
		t.Fatalf("limits off: note %q", sent.Note)
	}
}
