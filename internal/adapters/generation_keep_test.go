package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/adapters/codex"
	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// These tests are about what a kept registration lets a late hook of an earlier
// process do. A Codex hook carries only the thread id, so a late hook reads the
// current generation when it starts and passes the session fence, kept or not.
// A kept registration adds no path that a new one did not have.

// codexLateHook runs a hook of a Codex thread as an earlier process could send it.
func codexLateHook(t *testing.T, service *bus.Service, thread model.Session, event string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"session_id": thread.NativeID, "hook_event_name": event, "cwd": thread.CWD})
	if err := service.Hook(t.Context(), "codex", bytes.NewReader(raw), io.Discard); err != nil {
		t.Fatal("late hook", event, err)
	}
}

// codexKeptOrNewFixture registers a Codex thread with a message held for its
// permission prompt, then starts it again with the source: resume keeps its
// registration, clear replaces it.
func codexKeptOrNewFixture(t *testing.T, source string) (service *bus.Service, thread, current model.Session, msg model.Message) {
	t.Helper()
	store, _, _ := codexEndFixture(t, true)
	sender, key := registerAdapterSession(t, store, "codex")
	thread, _ = registerAdapterSession(t, store, "codex")
	service = &bus.Service{Store: store, Deliver: func(context.Context, model.Message, model.Session) model.Receipt {
		return model.NewReceipt(model.StatusApprovalBlocked)
	}}
	msg, err := service.Send(t.Context(), bus.SendRequest{Actor: sender.ID, Capability: key, To: thread.ID, MessageID: model.NewUUID(), Body: "held for the prompt"})
	if err != nil || !msg.IsQueuedForApproval() {
		t.Fatal("the message was not held", msg.Status, err)
	}
	permissionLifecycleHook(t, service, thread, "SessionStart", source)
	return service, thread, adapterTestSession(t, store, thread.ID), msg
}

// A late Stop or SessionEnd of the earlier process after a resume that kept the
// registration does what it does after a new registration: the chat is not
// retired, its held message is not settled by it, and its new capability still works.
func TestALateStopOrSessionEndOfAnEarlierCodexProcessCannotRetireTheChat(t *testing.T) {
	for source, keep := range map[string]bool{"resume": true, "clear": false} {
		for _, event := range []string{"Stop", "SessionEnd"} {
			t.Run(source+"/"+event, func(t *testing.T) {
				service, thread, current, msg := codexKeptOrNewFixture(t, source)
				if (current.Generation == thread.Generation) != keep {
					t.Fatalf("the start did not %s the registration", map[bool]string{true: "keep", false: "replace"}[keep])
				}
				codexLateHook(t, service, thread, event)
				after := adapterTestSession(t, service.Store, thread.ID)
				saved := adapterTestMessage(t, service.Store, msg.ID)
				if after.Retired || after.Generation != current.Generation {
					t.Fatalf("a late %s changed the registration: retired %v, same generation %v", event, after.Retired, after.Generation == current.Generation)
				}
				if keep && (!saved.Held && saved.Status == model.StatusNotSent) {
					t.Fatalf("a late %s settled the held message as not sent", event)
				}
			})
		}
	}
}

// A late PermissionRequest releases the held messages of this thread to this
// thread, after a kept registration as after a new one; it reaches no other chat.
func TestALatePermissionRequestOfAnEarlierCodexProcessReleasesOnlyToTheSameThread(t *testing.T) {
	for _, source := range []string{"resume", "clear"} {
		t.Run(source, func(t *testing.T) {
			service, thread, _, _ := codexKeptOrNewFixture(t, source)
			other, _ := registerAdapterSession(t, service.Store, "codex")
			var delivered []string
			service.Deliver = func(_ context.Context, _ model.Message, target model.Session) model.Receipt {
				delivered = append(delivered, target.ID)
				return model.NewReceipt(model.StatusSubmitted)
			}
			codexLateHook(t, service, thread, "PermissionRequest")
			for _, id := range delivered {
				if id != thread.ID || id == other.ID {
					t.Fatalf("a message went to %s, not to the thread %s", id, thread.ID)
				}
			}
		})
	}
}

// pausedCodex stops a Codex hook in the middle of its run, as the Cursor test does.
type pausedCodex struct {
	codex.Adapter
	arrived chan struct{}
	resume  chan struct{}
	used    *atomic.Bool
}

func (a pausedCodex) HandleHook(host agent.HookHost, event agent.HookInput, actor string, output io.Writer) (bool, error) {
	gate := func(operation string) {
		if operation == "update" && a.used.CompareAndSwap(false, true) {
			close(a.arrived)
			<-a.resume
		}
	}
	return a.Adapter.HandleHook(generationBarrierHost{LifecycleHost: host.(agent.LifecycleHost), gate: gate}, event, actor, output)
}

// A Codex hook that has started when the thread starts again: with a new
// registration the fence refuses it and nothing changes; with a kept
// registration it is not refused, and what it can do is only what is listed in
// the tests above (state, a held release): no retire, no ack, no lease.
func TestACodexHookInTheMiddleOfAStartIsRefusedOnlyByANewRegistration(t *testing.T) {
	for source, keep := range map[string]bool{"clear": false, "resume": true} {
		t.Run(source, func(t *testing.T) {
			store, thread, release, done := pausedCodexHook(t)
			service := bus.Service{Store: store}
			permissionLifecycleHook(t, &service, thread, "SessionStart", source)
			current := adapterTestSession(t, store, thread.ID)
			if (current.Generation == thread.Generation) != keep {
				t.Fatalf("source %q: generation kept %v, want %v", source, current.Generation == thread.Generation, keep)
			}
			before := cursorJournalBytes(t, store)
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			after := adapterTestSession(t, store, thread.ID)
			if !keep {
				if !reflect.DeepEqual(before, cursorJournalBytes(t, store)) {
					t.Fatal("a hook of the replaced registration changed the journal")
				}
				return
			}
			if after.State != model.StateBusy || after.Retired || after.Generation != current.Generation {
				t.Fatalf("after a kept registration: state %s, retired %v, same generation %v", after.State, after.Retired, after.Generation == current.Generation)
			}
		})
	}
}

// pausedCodexHook starts a PermissionRequest hook of a new Codex thread and
// waits until it stands in the middle of its run. release lets it go on; done
// gets its result.
func pausedCodexHook(t *testing.T) (store bus.Store, thread model.Session, release func(), done <-chan error) {
	t.Helper()
	store, _, _ = codexEndFixture(t, true)
	barrier := pausedCodex{arrived: make(chan struct{}), resume: make(chan struct{}), used: &atomic.Bool{}}
	claude, _ := store.Registry().Lookup("claude")
	cursor, _ := store.Registry().Lookup("cursor")
	registry, err := agent.NewRegistry(barrier, claude, cursor)
	if err != nil {
		t.Fatal(err)
	}
	store = store.With(bus.WithRegistry(registry))
	thread, _ = registerAdapterSession(t, store, "codex")
	var once sync.Once
	release = func() { once.Do(func() { close(barrier.resume) }) }
	t.Cleanup(release)
	raw, _ := json.Marshal(map[string]string{"session_id": thread.NativeID, "hook_event_name": "PermissionRequest", "cwd": thread.CWD})
	result := make(chan error, 1)
	service := bus.Service{Store: store}
	go func() { result <- service.Hook(t.Context(), "codex", bytes.NewReader(raw), io.Discard) }()
	select {
	case <-barrier.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the hook did not reach the barrier")
	}
	return store, thread, release, result
}
