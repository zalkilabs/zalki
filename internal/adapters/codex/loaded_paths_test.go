package codex

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// loadedPathService is a real service with the real Codex adapter. Its one Codex
// chat is stored with a real client profile (the folder of a fake control socket)
// and a valid thread ID. The fake app-server of that profile lists the thread as
// loaded only when loaded is true.
func loadedPathService(t *testing.T, loaded bool, queueFallback bool) (bus.Service, model.Session) {
	t.Helper()
	root, listener := listenCodexControl(t)
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		t.Fatal(err)
	}
	// The send path has verified this server, so discovery says the chat can wake.
	rememberCodexSupport(endpoint, root, codexSupportVerified)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", root)
	registry, err := agent.NewRegistry(New(queueFallback, filepath.Join(root, "fixture-config.json")))
	if err != nil {
		t.Fatal(err)
	}
	store, err := bus.NewStore(filepath.Join(t.TempDir(), "state"), registry, nil)
	if err != nil {
		t.Fatal(err)
	}
	chat, _, err := store.Register("codex", model.NewUUID(), "/workspace", nil)
	if err != nil {
		t.Fatal(err)
	}
	thread := chat.NativeID
	if !loaded {
		thread = model.NewUUID() // the server lists another thread
	}
	spec := fakeCodex{Home: root, Thread: thread}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handleFakeCodex(w, r, spec) })}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	return bus.Service{Store: store}, chat
}

// The list_agents path: the rows come from discovery, which has cleaned the
// profile and the thread ID away, and the view still finds the stored record.
// Discovery itself says that the chat can wake (the server is verified), so only
// the view can show idle_wake false.
func TestTheListAgentsPathShowsAChatThatIsNotLoaded(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		service, chat := loadedPathService(t, loaded, false)
		rows, _, err := service.DiscoverWithWarnings("", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].IdleWake != nil {
			t.Fatalf("discovery must leave idle_wake out for a verified server: %+v", rows)
		}
		got := service.ShowLoadedChats(t.Context(), rows)[0]
		if cannot := got.IdleWake != nil && !*got.IdleWake; cannot == loaded || got.ID != chat.ID {
			t.Fatalf("loaded %v: idle_wake false shown = %v, row %+v", loaded, cannot, got)
		}
	}
}

// The zalki list path: the listed sessions are cleaned too, and the question
// still reaches the client of the stored profile.
func TestTheListCommandPathFindsAChatThatIsNotLoaded(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		service, chat := loadedPathService(t, loaded, false)
		sessions, _, err := service.Store.ListWithWarnings()
		if err != nil {
			t.Fatal(err)
		}
		if len(sessions) != 1 || sessions[0].NativeConfigDir != "" || sessions[0].NativeID != "" {
			t.Fatalf("the listed sessions must stay cleaned: %+v", sessions)
		}
		if notLoaded := service.NotLoadedChats(t.Context(), sessions)[chat.ID]; notLoaded == loaded {
			t.Fatalf("loaded %v: not loaded answer = %v", loaded, notLoaded)
		}
	}
}

// When the queue fallback is on, this view is left out: neither path changes
// the row or reports the chat.
func TestWithTheQueueFallbackOnNoPathSaysThatAChatIsNotLoaded(t *testing.T) {
	service, _ := loadedPathService(t, false, true)
	rows, _, err := service.DiscoverWithWarnings("", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := service.ShowLoadedChats(t.Context(), rows)[0]; got.IdleWake != rows[0].IdleWake {
		t.Fatalf("the row must be left unchanged: %+v", got)
	}
	sessions, _, err := service.Store.ListWithWarnings()
	if err != nil {
		t.Fatal(err)
	}
	if got := service.NotLoadedChats(t.Context(), sessions); len(got) != 0 {
		t.Fatalf("not loaded = %v, want none", got)
	}
}
