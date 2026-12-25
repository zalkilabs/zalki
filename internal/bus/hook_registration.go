package bus

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
)

// Capture one immutable generation before any session-side operation. Only a
// trusted normalized prompt may create absence. Store.locked recovers an older
// WAL first, so its committed registration is never charged a second time.
func prepareHookRuntime(s Store, kind, actor string, event agent.HookInput) (hookRuntime, error) {
	h := hookRuntime{store: s, actor: actor, kind: kind, event: event.Event, generationBound: true}
	err := s.locked(func() error {
		v, err := s.session(actor)
		if errors.Is(err, os.ErrNotExist) && event.AllowRegistration && (event.Event == "UserPromptSubmit" || event.Event == "Activity") {
			if err := fenceRegistration(s, actor); err != nil {
				return err
			}
			v, err = registerPromptAbsent(s, kind, actor, event, time.Now().UTC(), fsutil.WriteAtomic)
			h.registered = err == nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return errStaleHook
		}
		if err != nil {
			return err
		}
		native, err := canonicalNativeID(event.SessionID)
		if err != nil || v.NativeID != native {
			return model.NewError(model.CodeConflict, "native session identity collision")
		}
		h.generation = v.Generation
		return nil
	})
	return h, err
}

// fenceRegistration stops a prompt or activity hook from registering a chat that was
// replaced: its record is the reason it has no row. The hook is then stale, as for
// any chat core does not know. A record that cannot be read stops it with an error.
func fenceRegistration(s Store, actor string) error {
	_, replaced, err := replacementOf(s, actor)
	if err != nil {
		return err
	}
	if replaced {
		return errStaleHook
	}
	return nil
}

// The caller already proved ENOENT under the existing Store lock. Construction
// is shared with sessionStart. The durable quota debit precedes the unchanged
// session/event WAL; an unsuccessful registration may spend one attempt.
func registerPromptAbsent(s Store, kind, actor string, event agent.HookInput, now time.Time, write func(string, []byte) error) (model.Session, error) {
	v, _, err := newRegistration(s, kind, event.SessionID, event.CWD, nil, event)
	if err != nil {
		return v, err
	}
	if v.ID != actor {
		return v, model.NewError(model.CodeInvalidIdentity, "prompt registration identity mismatch")
	}
	if err := debitPromptRegistration(s.dir, actor, now, write); err != nil {
		return v, err
	}
	if err := saveSessionFor(s, v, model.CauseRegister); err != nil {
		return v, err
	}
	s.logEvent(slog.LevelInfo, "session.registered", eventData{Actor: actor, Agent: kind, Generation: v.Generation, State: v.State})
	return v, nil
}

// Hook metadata is initialized before either native creation path publishes.
// Generic per-session policy belongs unconditionally in newRegistration.
func initializeHookRegistration(s Store, kind string, event agent.HookInput, v *model.Session) {
	if event.SessionTitle != nil && (*event.SessionTitle == "" || model.ValidName(*event.SessionTitle)) {
		v.Name = *event.SessionTitle
		if v.Name != "" {
			v.NameSource = kind + "_session_title_hook"
		}
	}
	s.updateOwner(v, kind, true)
	v.HookBuild = currentExecutable.loadedBuild
}

// startOnPrompt registers the chat of a prompt hook as a start (only for an adapter that asks for it) when core has no record of it, or only a
// retired one, and the adapter accepts the call as the start of an open chat (see
// agent.Lifecycle.StartsOnPrompt). The start's own reply is not written: the client reads a prompt hook's
// reply as a prompt reply. A call the adapter refuses changes nothing, and a failure is logged and does
// not fail the prompt: the prompt then goes on as the prompt of a chat core does not know.
func (s *Service) startOnPrompt(kind string, adapter agent.Adapter, hooks agent.HookAdapter, event agent.HookInput, id string, life agent.Lifecycle, trace *hookTrace) {
	if event.Event != "UserPromptSubmit" || !life.StartsOnPrompt || !needsStart(s.Store, id) {
		return
	}
	start := event
	start.Event, start.StartOnPrompt = "SessionStart", true
	refusal := foreignClient(s.Store.registry, kind, adapter, start, true, trace)
	trace.foreign = nil
	if refusal != nil {
		return
	}
	err := s.startSession(kind, hooks, start, id, io.Discard, trace)
	if err != nil {
		s.Store.logEvent(slog.LevelWarn, "hook.start_on_prompt_failed", eventData{Agent: kind, Actor: id, HookEvent: event.Event, Err: err})
	}
}

// needsStart says whether core has no record of the chat or only a retired one. A record that cannot be
// read is not a reason to start the chat again.
func needsStart(s Store, id string) bool {
	if _, replaced, err := replacementOf(s, id); replaced || err != nil {
		return false
	}
	v, err := s.session(id)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && v.Retired
}
