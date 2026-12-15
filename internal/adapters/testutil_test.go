package adapters_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalkilabs/zalki/internal/adapters"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func adapterTestStore(t *testing.T) bus.Store {
	t.Helper()
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), adapters.Builtin(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func registerAdapterSession(t *testing.T, store bus.Store, kind string) (model.Session, string) {
	t.Helper()
	var endpoint *model.Endpoint
	if kind == "claude" {
		endpoint = &model.Endpoint{Path: "/fixture/not-a-real-socket"}
	}
	session, key, err := store.Register(kind, model.NewUUID(), "/workspace", endpoint)
	if err != nil {
		t.Fatal(err)
	}
	return session, key
}

func writeTestJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func adapterTestSession(t *testing.T, store bus.Store, id string) model.Session {
	t.Helper()
	var session model.Session
	data, err := os.ReadFile(filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(id, ":", "_")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &session); err != nil {
		t.Fatal(err)
	}
	adapter, err := store.Registry().Lookup(session.Kind)
	if err != nil {
		t.Fatal(err)
	}
	if codec, ok := adapter.(interface {
		DecodeState(agent.StateInput) (json.RawMessage, error)
	}); ok {
		if session.AdapterState, err = codec.DecodeState(agent.StateInput{State: session.AdapterState}); err != nil {
			t.Fatal(err)
		}
	}
	session.Receive = adapter.ReceiveCapabilities(session)
	return session
}

func adapterTestMessage(t *testing.T, store bus.Store, id string) model.Message {
	t.Helper()
	var message model.Message
	data, err := os.ReadFile(filepath.Join(store.Dir(), "messages", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &message); err != nil {
		t.Fatal(err)
	}
	return message
}

func saveAdapterTestSession(store bus.Store, session model.Session) error {
	return writeTestJSON(filepath.Join(store.Dir(), "sessions", strings.ReplaceAll(session.ID, ":", "_")+".json"), session)
}

// hookReader is the input of a hook call. A real Claude Code call always carries a transcript path
// (TestMain sets CLAUDECODE, as Claude Code does), so the helper adds one for kind claude. Without
// it the call would look like another program's and be refused quietly.
func hookReader(kind string, raw []byte) io.Reader {
	if kind != "claude" {
		return bytes.NewReader(raw)
	}
	var row map[string]any
	if json.Unmarshal(raw, &row) != nil {
		return bytes.NewReader(raw)
	}
	if _, ok := row["transcript_path"]; !ok {
		row["transcript_path"] = "/fixture/transcript.jsonl"
	}
	out, _ := json.Marshal(row)
	return bytes.NewReader(out)
}

func attestAdapterCall(store bus.Store, meta map[string]any) (bus.CallGrant, bool, error) {
	service := bus.Service{Store: store}
	return service.AttestCall(meta)
}

func recordAdapterCall(t *testing.T, store bus.Store, session model.Session, callID string) {
	t.Helper()
	before := adapterTestSession(t, store, session.ID)
	service := bus.Service{Store: store}
	native := strings.TrimPrefix(session.ID, session.Kind+":")
	var out string
	var err error
	switch session.Kind {
	case "claude":
		out, err = claudePreToolUse(t, &service, native, callID)
	case "codex":
		out, err = codexPreToolUse(t, &service, native, callID)
	default:
		t.Fatalf("no recorded-call hook fixture for %s", session.Kind)
	}
	if err != nil || out != "" {
		t.Fatalf("the PreToolUse hook must succeed without output: %q %v", out, err)
	}
	after := adapterTestSession(t, store, session.ID)
	if after.State != before.State || after.UpdatedAt != before.UpdatedAt || after.Generation != before.Generation {
		t.Fatal("a PreToolUse hook changed session state, generation or update time")
	}
}

// callProof gives a session the proof of one running tool call, the way the
// server does for a Codex call: the hook records the call, and the server takes
// the record. The proof ends when the test ends.
func callProof(t *testing.T, store bus.Store, session model.Session) string {
	t.Helper()
	callID := model.NewUUID()
	recordAdapterCall(t, store, session, callID)
	grant, attested, err := attestAdapterCall(store, map[string]any{"callId": callID, "threadId": strings.TrimPrefix(session.ID, "codex:")})
	if err != nil || !attested {
		t.Fatalf("no proof for the call: attested %v err %v", attested, err)
	}
	t.Cleanup(grant.Release)
	return grant.Proof
}

// adapterListenerService uses the fixture's current Store options for this entry.
func adapterListenerService(store bus.Store) *bus.Service {
	return &bus.Service{Store: store}
}
