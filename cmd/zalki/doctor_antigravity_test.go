package main

import (
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters/antigravity"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// A live Antigravity chat without a wake helper gets one note, with the plain
// next step of the Antigravity adapter: the chat is asked by itself at its next
// reply, and how to turn idle wake off is named.
func TestDoctorNamesAnAntigravityChatWithoutAWakeHelper(t *testing.T) {
	hint := antigravity.New(true).RecoveryHint(model.SessionDiagnostic{ListenerHealth: "not_armed"})
	report := bus.DiagnosticReport{
		Agents: []bus.AgentDiagnostic{{Kind: "antigravity", Label: "Antigravity", Found: true}},
		Sessions: []model.SessionDiagnostic{
			{ID: "antigravity:1", Kind: "antigravity", Liveness: model.LivenessAlive, ListenerHealth: "not_armed", RecoveryHint: hint},
			{ID: "antigravity:2", Kind: "antigravity", Liveness: model.LivenessAlive, ListenerHealth: "running"},
			{ID: "antigravity:3", Kind: "antigravity", Liveness: model.LivenessAlive, ListenerHealth: ""},
		},
	}
	got := listenerChecks(report)
	if len(got) != 1 || got[0].Status != checkNote || !strings.HasPrefix(got[0].Name, "Antigravity: 1 session has no running listener") {
		t.Fatalf("notes = %+v", got)
	}
	for _, want := range []string{"no wake helper runs yet", "once each time Antigravity starts", "after a refusal it asks again at the next start", "zalki config set antigravity.idle_wake false"} {
		if !strings.Contains(got[0].Fix, want) {
			t.Errorf("next step %q lacks %q", got[0].Fix, want)
		}
	}
}
