package adapters_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// claudeHook runs one hook with the JSON the client sends.
func claudeHook(t *testing.T, service *bus.Service, payload string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := service.Hook(t.Context(), "claude", hookReader("claude", []byte(payload)), &out)
	return out.String(), err
}

// A turn that ends with an API error sends StopFailure and no Stop (Claude Code
// 2.1.333, seen live). The chat is ready again, with the payload the client sends.
func TestAClaudeStopFailureMakesABusyChatReady(t *testing.T) {
	store := adapterTestStore(t)
	session, _ := registerAdapterSession(t, store, "claude")
	service := bus.Service{Store: store}
	native := strings.TrimPrefix(session.ID, "claude:")
	prompt := `{"session_id":"` + native + `","cwd":"/workspace","hook_event_name":"UserPromptSubmit","prompt_id":"p-1","permission_mode":"default","prompt":"hello"}`
	if _, err := claudeHook(t, &service, prompt); err != nil {
		t.Fatal(err)
	}
	if got := adapterTestSession(t, store, session.ID).State; got != model.StateBusy {
		t.Fatalf("state after the prompt = %q, want busy", got)
	}
	failure := `{"session_id":"` + native + `","cwd":"/workspace","hook_event_name":"StopFailure","prompt_id":"p-1","effort":{"level":"high"},"error":"model_not_found","last_assistant_message":"There is an issue with the selected model."}`
	if out, err := claudeHook(t, &service, failure); err != nil || out != "" {
		t.Fatalf("the hook must succeed and print nothing: %q %v", out, err)
	}
	if got := adapterTestSession(t, store, session.ID).State; got != model.StateReady {
		t.Fatalf("state after StopFailure = %q, want ready", got)
	}
	// The turn did not end normally: the change is recorded as an interrupt, not a stop.
	records, err := filepath.Glob(filepath.Join(store.Dir(), "events", "records", "*.json"))
	if err != nil || len(records) == 0 {
		t.Fatalf("no event records: %v", err)
	}
	sort.Strings(records)
	last, err := os.ReadFile(records[len(records)-1])
	var record struct {
		Event struct {
			Session struct {
				Cause string `json:"cause"`
			} `json:"session"`
		} `json:"event"`
	}
	if err != nil || json.Unmarshal(last, &record) != nil || record.Event.Session.Cause != "interrupt" {
		t.Fatalf("the last event is not an interrupt: %v\n%s", err, last)
	}
}

// StopFailure never makes a chat busy, never revives a chat that ended and never
// registers a chat Zalki does not know.
func TestAClaudeStopFailureChangesNothingElse(t *testing.T) {
	store := adapterTestStore(t)
	service := bus.Service{Store: store}
	unknown := model.NewUUID()
	failure := `{"session_id":"` + unknown + `","cwd":"/workspace","hook_event_name":"StopFailure","error":"unknown"}`
	_, _ = claudeHook(t, &service, failure)
	if files, err := os.ReadDir(filepath.Join(store.Dir(), "sessions")); err != nil && !os.IsNotExist(err) || len(files) != 0 {
		t.Fatalf("a StopFailure of an unknown chat left session files %v (%v)", files, err)
	}
	session, _ := registerAdapterSession(t, store, "claude")
	native := strings.TrimPrefix(session.ID, "claude:")
	end := `{"session_id":"` + native + `","cwd":"/workspace","hook_event_name":"SessionEnd","reason":"other"}`
	if _, err := claudeHook(t, &service, end); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeHook(t, &service, strings.ReplaceAll(failure, unknown, native)); err != nil {
		t.Fatal(err)
	}
	if got := adapterTestSession(t, store, session.ID); !got.Retired {
		t.Fatalf("a StopFailure revived a chat that ended: %+v", got)
	}
}
