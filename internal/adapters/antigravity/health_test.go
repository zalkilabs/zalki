package antigravity

import (
	"strings"
	"testing"
	"unicode"

	"github.com/zalkilabs/zalki/internal/model"
)

type healthStub struct{ status model.ListenerStatus }

func (h healthStub) Listener(model.Session) model.ListenerStatus { return h.status }

// With idle wake on, a live chat without a running helper is "not armed", so
// that the doctor names it; a running helper is "running"; with idle wake off
// the adapter says nothing about helpers.
func TestHealthNamesAChatWithoutARunningHelper(t *testing.T) {
	cases := []struct {
		name      string
		wake      bool
		status    model.ListenerStatus
		transport string
		listener  string
	}{
		{"running", true, model.ListenerRunning, "agentapi_wake_helper", "running"},
		{"none", true, model.ListenerNone, "deferred", "not_armed"},
		{"stale", true, model.ListenerStale, "deferred", "not_armed"},
		{"unleased", true, model.ListenerUnleased, "deferred", "not_armed"},
		{"wake off", false, model.ListenerNone, "deferred", ""},
	}
	for _, c := range cases {
		transport, listener := New(c.wake).Health(healthStub{c.status}, model.Session{})
		if transport != c.transport || listener != c.listener {
			t.Errorf("%s: health = %q, %q, want %q, %q", c.name, transport, listener, c.transport, c.listener)
		}
	}
}

// The doctor's next step names the situation in plain words, says that the chat
// is asked by itself, and says how to turn idle wake off. It is for a chat that is
// not armed only.
func TestRecoveryHintIsForAChatThatIsNotArmedOnly(t *testing.T) {
	hint := New(true).RecoveryHint(model.SessionDiagnostic{ListenerHealth: "not_armed"})
	for _, want := range []string{"no wake helper", "once each time Antigravity starts", "after a refusal it asks again at the next start", "zalki config set antigravity.idle_wake false"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q lacks %q", hint, want)
		}
	}
	if len(hint) > 512 || strings.ContainsFunc(hint, unicode.IsControl) {
		t.Errorf("hint is too long or has a control character: %q", hint)
	}
	for _, other := range []string{"running", "", "stale"} {
		if got := New(true).RecoveryHint(model.SessionDiagnostic{ListenerHealth: other}); got != "" {
			t.Errorf("health %q got the hint %q", other, got)
		}
	}
}
