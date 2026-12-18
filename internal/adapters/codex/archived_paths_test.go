package codex

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// archivedWorld is a real store with the real Codex adapter: two chats that have
// the name RMT-ep16 and live in one real profile folder, and a sender. The fake
// app-server of the profile says that the first chat is archived and the second
// is active, unless bothActive is set.
type archivedWorld struct {
	service     bus.Service
	first, next model.Session
	sender      model.Session
	key         string
	listCalls   *atomic.Int32
	askedAbout  *sync.Map // thread IDs that a list request named
}

func newArchivedWorld(t *testing.T, bothActive bool) archivedWorld {
	t.Helper()
	root, listener := listenCodexControl(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", root)
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		t.Fatal(err)
	}
	rememberCodexSupport(endpoint, root, codexSupportVerified)
	registry, err := agent.NewRegistry(New(false, filepath.Join(root, "fixture-config.json")))
	if err != nil {
		t.Fatal(err)
	}
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := archivedWorld{service: bus.Service{Store: store}, listCalls: new(atomic.Int32), askedAbout: new(sync.Map)}
	w.first, _, err = store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.next, _, err = store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.sender, w.key, err = store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	var index strings.Builder
	for _, v := range []model.Session{w.first, w.next} {
		line, _ := json.Marshal(map[string]string{"id": v.NativeID, "thread_name": "RMT-ep16"})
		index.Write(line)
		index.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(root, "session_index.jsonl"), []byte(index.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	archived := []string{w.first.NativeID}
	if bothActive {
		archived = nil
	}
	spec := fakeCodex{Home: root, Thread: w.next.NativeID, Version: "0.178.0",
		BeforeResponse: func(method string) {
			if method == "thread/list" {
				w.listCalls.Add(1)
			}
		},
		ThreadList: func(params map[string]any) codexFakeReply {
			for _, id := range mustIncluded(params) {
				w.askedAbout.Store(id, true)
			}
			return listsLike([]string{w.next.NativeID}, archived)(params)
		}}
	server := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { handleFakeCodex(rw, r, spec) })}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	return w
}

// The list_agents path: discovery has cleaned the profile and the thread IDs
// away, and the view still shows the archived chat.
func TestTheListAgentsPathShowsAnArchivedChat(t *testing.T) {
	w := newArchivedWorld(t, false)
	rows, _, err := w.service.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.State == "archived" {
			t.Fatalf("discovery must not know about archive: %+v", row)
		}
	}
	shown := w.service.ShowArchivedChats(t.Context(), rows)
	states := map[string]model.SessionState{}
	for _, row := range shown {
		states[row.ID] = row.State
	}
	if states[w.first.ID] != "archived" || states[w.next.ID] == "archived" || states[w.sender.ID] == "archived" {
		t.Fatalf("states = %v", states)
	}
}

// The zalki list path: the listed sessions are cleaned too.
func TestTheListCommandPathFindsAnArchivedChat(t *testing.T) {
	w := newArchivedWorld(t, false)
	sessions, _, err := w.service.Store.ListWithWarnings()
	if err != nil {
		t.Fatal(err)
	}
	got := w.service.ArchivedChats(t.Context(), sessions)
	if len(got) != 1 || !got[w.first.ID] {
		t.Fatalf("archived = %v, want only %s", got, w.first.ID)
	}
}

func (w archivedWorld) send(t *testing.T, to string) error {
	t.Helper()
	_, err := w.service.Send(t.Context(), bus.SendRequest{Actor: w.sender.ID, Capability: w.key, To: to, Body: "hello"})
	return err
}

// The refusal of the ambiguous name marks the chat that Codex archived, with both
// exact IDs listed. Nothing is reserved.
func TestTheAmbiguousNameRefusalMarksTheChatThatCodexArchived(t *testing.T) {
	w := newArchivedWorld(t, false)
	err := w.send(t, "RMT-ep16")
	if err == nil || model.ErrorCodeOf(err) != model.CodeConflict {
		t.Fatalf("send = %v", err)
	}
	text := err.Error()
	if !strings.Contains(text, w.first.ID+" (folder /workspace, active now, archived)") ||
		!strings.Contains(text, w.next.ID+" (folder /workspace, active now)") || strings.Count(text, "archived") != 1 {
		t.Fatalf("refusal = %s", text)
	}
	if w.listCalls.Load() != 2 {
		t.Fatalf("%d list requests, want the two of one question", w.listCalls.Load())
	}
	if entries, _ := os.ReadDir(filepath.Join(w.service.Store.Dir(), "messages")); len(entries) != 0 {
		t.Fatalf("%d messages were reserved", len(entries))
	}
}

// Without a proof the refusal has no mark: both chats look active.
func TestWithoutAProofTheRefusalHasNoMark(t *testing.T) {
	w := newArchivedWorld(t, true)
	err := w.send(t, "RMT-ep16")
	if err == nil || model.ErrorCodeOf(err) != model.CodeConflict || strings.Contains(err.Error(), "archived") {
		t.Fatalf("send = %v", err)
	}
}

// No question is asked for a send to an exact ID, whether the chat is archived or not.
func TestNoQuestionIsAskedForAnExactIDSend(t *testing.T) {
	w := newArchivedWorld(t, false)
	_ = w.send(t, w.first.ID)
	_ = w.send(t, w.next.ID)
	if w.listCalls.Load() != 0 {
		t.Fatalf("%d list requests for sends to exact IDs", w.listCalls.Load())
	}
}

// holdOnDisk gives the stored record of a chat the state and the number of held
// approvals that the test wants. The file keeps every other field.
func (w archivedWorld) holdOnDisk(t *testing.T, v model.Session, state model.SessionState, held int) {
	t.Helper()
	path := filepath.Join(w.service.Store.Dir(), "sessions", "codex_"+v.NativeID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record["state"], record["approval_held"] = string(state), held
	raw, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// An archived chat whose stored record holds approvals keeps its state on both
// ways to show it, for a ready and for a busy chat, and so does a chat whose
// stored state is an approval. Codex is not asked about them.
func TestAChatWithHeldApprovalsIsNotShownAsArchived(t *testing.T) {
	for _, held := range []struct {
		state model.SessionState
		count int
	}{{model.StateReady, 2}, {model.StateBusy, 2}, {model.StateApproval, 0}} {
		t.Run(string(held.state), func(t *testing.T) {
			w := newArchivedWorld(t, false)
			w.holdOnDisk(t, w.first, held.state, held.count)
			if ids := w.archivedOnBothWays(t); len(ids) != 0 {
				t.Fatalf("shown as archived: %v", ids)
			}
			if _, asked := w.askedAbout.Load(w.first.NativeID); asked {
				t.Fatal("Codex was asked about a chat that holds approvals")
			}
			if _, asked := w.askedAbout.Load(w.next.NativeID); !asked {
				t.Fatal("the other chats were not asked about: the test shows nothing")
			}
		})
	}
}

// archivedOnBothWays returns the IDs that list_agents or zalki list would show as archived.
func (w archivedWorld) archivedOnBothWays(t *testing.T) []string {
	t.Helper()
	var ids []string
	rows, _, err := w.service.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range w.service.ShowArchivedChats(t.Context(), rows) {
		if row.State == "archived" {
			ids = append(ids, row.ID)
		}
	}
	sessions, _, err := w.service.Store.ListWithWarnings()
	if err != nil {
		t.Fatal(err)
	}
	for id := range w.service.ArchivedChats(t.Context(), sessions) {
		ids = append(ids, id)
	}
	return ids
}
