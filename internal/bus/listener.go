package bus

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/platform"
)

// Lease is one process's exclusive ownership of a registration's listener. It
// holds the nonblocking lifetime lock for its whole life and never holds the
// journal lock while waiting on that lock or on socket IO. Lock order is
// always lifetime lock first, then journal lock.
//
// A Lease is used by one goroutine. Every journal operation re-checks that the
// session still records this lease's ID, generation and endpoint, so a lease
// superseded by recovery, re-registration or another listener cannot confirm,
// validate or clear anything.
type Lease struct {
	store                     Store
	actor, kind, key, id, gen string
	fd                        int
	endpoint                  *model.Endpoint
	confirmed, closed         bool
	wakeID                    string
	wakePrinted               bool
	cycleID                   string
	// release ends the in-memory proof that stands for key, when the lease was
	// acquired without a capability.
	release func()
}

// listenerLeases is the lifetime lock work of a Store: where a registration's
// listener lock file is, whether it is held, and what that says about the
// listener. It is a separate type so this work adds no methods to Store.
type listenerLeases struct{ store Store }

// listeners returns the listener lock work for s.
func listeners(s Store) listenerLeases { return listenerLeases{s} }

func (q listenerLeases) listenerLockPath(kind, actor string) string {
	return filepath.Join(q.store.dir, kind+"-listener-"+strings.TrimPrefix(actor, kind+":")+".lock")
}

// removeFreeListenerLock reports whether the listener lock file is present and
// unlocked. The journal lock is already held, so the flock is nonblocking and
// cannot deadlock a listener that takes the locks in the opposite order.
// remove unlinks the file only in that case.
func (q listenerLeases) removeFreeListenerLock(kind, actor string, remove bool) (bool, error) {
	path := q.listenerLockPath(kind, actor)
	fd, err := platform.OpenLockFile(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer platform.CloseLockFile(fd) //nolint:errcheck // Descriptor cleanup after the nonblocking lock attempt.
	if err := platform.LockExclusive(fd, true); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		}
		return false, err
	}
	defer platform.Unlock(fd) //nolint:errcheck // Closing the descriptor also releases the lock.
	if !remove {
		return true, nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// lockHeld reports whether some process holds the registration's lifetime lock.
// A missing or unlocked lock file is not evidence of a live listener.
func (q listenerLeases) lockHeld(v model.Session) bool {
	fd, err := platform.OpenLockFile(q.listenerLockPath(v.Kind, v.ID), false)
	if err != nil {
		return false
	}
	defer platform.CloseLockFile(fd) //nolint:errcheck // Descriptor cleanup after the liveness check.
	err = platform.LockExclusive(fd, true)
	if err == nil {
		_ = platform.Unlock(fd) // Closing the descriptor also releases the lock.
		return false
	}
	return errors.Is(err, syscall.EWOULDBLOCK)
}

// listenerStatus checks the lease against its bound endpoint and the lifetime
// lock. A socket left behind by a crash is insufficient evidence of a listener.
func (q listenerLeases) listenerStatus(v model.Session) model.ListenerStatus {
	held := q.lockHeld(v)
	switch {
	case v.Listener != nil && held && v.Listener.Generation == v.Generation && agent.CheckEndpoint(&v.Listener.Endpoint) == nil:
		return model.ListenerRunning
	case v.Listener != nil:
		return model.ListenerStale
	case held:
		return model.ListenerUnleased
	}
	return model.ListenerNone
}

// AcquireListenerLease authenticates the registration's own capability and
// takes its lifetime lock. Only one lease per registration can exist at a time.
func (s Store) AcquireListenerLease(actor, key string) (lease *Lease, err error) {
	defer func() { logListenerStartFailure(s, actor, err) }()
	var v model.Session
	err = s.locked(func() error {
		var err error
		if v, err = s.authenticate(actor, key); err != nil {
			return err
		}
		return requireListenerKind(s, v)
	})
	if err != nil {
		return nil, err
	}
	return takeListenerLock(s, v, actor, key, nil)
}

func logListenerStartFailure(s Store, actor string, err error) {
	if err != nil {
		s.logEvent(slog.LevelWarn, "listener.start_failed", eventData{Actor: actor, Err: err})
	}
}

// requireListenerKind refuses a session whose client does not take a listener.
func requireListenerKind(s Store, v model.Session) error {
	_, err := listenerAdapter(s, v)
	return err
}

func listenerAdapter(s Store, v model.Session) (agent.Adapter, error) {
	adapter, err := s.registry.Lookup(v.Kind)
	if err != nil {
		return nil, err
	}
	if !adapter.ReceiveCapabilities(v).RequiresListener {
		return nil, model.NewError(model.CodeInvalidInput, "a native listener requires your own listener-capable identity")
	}
	return adapter, nil
}

// takeListenerLock takes the registration's lifetime lock and builds the lease.
// release, when set, ends the in-memory proof that stands for key.
func takeListenerLock(s Store, v model.Session, actor, key string, release func()) (*Lease, error) {
	fd, err := acquireListenerLock(listeners(s).listenerLockPath(v.Kind, actor), platform.OpenLockFile)
	if err != nil {
		return nil, err
	}
	return &Lease{store: s, actor: actor, kind: v.Kind, key: key, id: newID(), gen: v.Generation, fd: fd, release: release}, nil
}

// acquireListenerLock flocks path and keeps the descriptor only while it still
// refers to the directory entry. Prune can unlink the file after open and
// before flock; the flock would then succeed on an unlinked inode and a second
// acquire would lock a new file at the same path.
func acquireListenerLock(path string, open func(string, bool) (int, error)) (int, error) {
	var last error
	for range 3 {
		fd, err := open(path, true)
		if err != nil {
			return -1, err
		}
		if err := platform.LockExclusive(fd, true); err != nil {
			_ = platform.CloseLockFile(fd)
			return -1, model.NewError(model.CodeConflict, "this conversation already has a listener; keep its original native task")
		}
		linked, err := lockFileStillLinked(fd, path)
		if err != nil {
			_ = platform.CloseLockFile(fd)
			return -1, err
		}
		if linked {
			return fd, nil
		}
		_ = platform.CloseLockFile(fd)
		last = model.NewError(model.CodeConflict, "listener lock changed while it was being acquired")
	}
	return -1, last
}

func lockFileStillLinked(fd int, path string) (bool, error) {
	return platform.Linked(fd, path)
}

// Generation is the registration generation this lease was acquired for.
func (l *Lease) Generation() string { return l.gen }

func (l *Lease) owns(v model.Session) bool {
	return l.endpoint != nil && v.Generation == l.gen && v.Listener != nil &&
		v.Listener.ID == l.id && v.Listener.Generation == l.gen && v.Listener.Endpoint == *l.endpoint
}

// Arm records endpoint as the registration's listener. It re-authenticates the
// capability, so a credential rotated since acquisition cannot arm, even when
// the generation is unchanged. Any stale lease record is replaced: holding the
// lifetime lock proves no other lease is alive.
func (l *Lease) Arm(endpoint *model.Endpoint) error {
	if l.closed || l.endpoint != nil {
		return errors.New("listener lease is closed or already armed")
	}
	if err := agent.CheckEndpoint(endpoint); err != nil {
		return err
	}
	bound := *endpoint
	err := l.store.locked(func() error {
		current, err := l.store.authenticate(l.actor, l.key)
		if err != nil {
			return err
		}
		if current.Generation != l.gen {
			return model.NewError(model.CodeConflict, "registration changed while arming its listener")
		}
		if l.cycleID != "" && !l.ownsCycle(current) {
			return model.NewError(model.CodeConflict, "this listener start is no longer active")
		}
		current.Listener = &model.ListenerLease{ID: l.id, Generation: l.gen, Endpoint: bound}
		return l.store.saveSession(current)
	})
	if err == nil {
		l.endpoint = &bound
	}
	return err
}

// Confirm completes setup after the listener announced itself, applying the
// adapter's next state in the same save. A listener that could not announce
// itself never confirms, so the adapter's recovery guard stays in place.
func (l *Lease) Confirm(policy func(model.SessionView) (json.RawMessage, error)) error {
	err := l.store.locked(func() error {
		current, err := l.store.session(l.actor)
		if err != nil {
			return err
		}
		if !l.owns(current) {
			return model.NewError(model.CodeConflict, "registration changed while completing listener setup")
		}
		next, err := policy(viewOf(current))
		if err != nil {
			return err
		}
		if err := l.store.applyAdapterState(&current, next); err != nil {
			return err
		}
		return l.store.saveSession(current)
	})
	if err != nil {
		return err
	}
	l.confirmed = true
	l.store.logEvent(slog.LevelInfo, "listener.armed", eventData{Actor: l.actor, Generation: l.gen})
	return nil
}

// ValidateDelivery checks that this lease is still the active recipient and
// that messageID is one of its registration's pending messages. It reports
// whether the message was already acknowledged.
func (l *Lease) ValidateDelivery(messageID string) (acknowledged bool, err error) {
	policy := cyclePolicy(l.store, l.kind)
	err = l.store.locked(func() error {
		current, err := l.store.session(l.actor)
		if err != nil {
			return err
		}
		message, err := l.pendingWakeMessage(current, messageID)
		if err != nil {
			return err
		}
		acknowledged = message.AcknowledgedAt != ""
		if !acknowledged && policy != nil {
			return l.prepareWake(current, policy, message.ID)
		}
		return nil
	})
	return acknowledged, err
}

func (l *Lease) pendingWakeMessage(current model.Session, id string) (model.Message, error) {
	if current.Retired || !l.owns(current) || current.State == model.StateApproval {
		return model.Message{}, errors.New("listener is no longer the active recipient")
	}
	message, err := l.store.message(id)
	if err != nil || message.To != l.actor || message.TargetGeneration != l.gen || (!model.HookPendingStatus(message.Status) && message.Status != model.StatusContextEmitted) {
		return model.Message{}, errors.New("hint does not refer to this recipient's pending message")
	}
	return message, checkPluginMessageDelivery(l.store, message)
}

// Held reports whether the session still records this lease, so that it can still
// confirm, validate and clear. A superseded or released lease reports false.
func (l *Lease) Held() bool {
	held := false
	_ = l.store.readLocked(func() error {
		current, err := l.store.session(l.actor)
		held = err == nil && l.owns(current)
		return nil
	})
	return held
}

// OnScreen reports whether this lease's chat is the chat on screen in its client
// process. A closed lease reports false.
func (l *Lease) OnScreen() bool { return !l.closed && l.store.IsActiveChat(l.actor) }

// Idle reports whether this lease's chat is ready to start a turn: the session is
// still the one that holds this lease and its state is ready, not busy and not
// waiting for a permission answer.
func (l *Lease) Idle() bool {
	idle := false
	_ = l.store.readLocked(func() error {
		current, err := l.store.session(l.actor)
		idle = err == nil && !current.Retired && l.owns(current) && current.State == model.StateReady
		return nil
	})
	return idle
}

// WakeConfirmed reports whether a hook has taken the message into a model call
// since it was sent, or the recipient already acknowledged it.
func (l *Lease) WakeConfirmed(messageID string) bool {
	taken := false
	_ = l.store.readLocked(func() error {
		message, err := l.store.message(messageID)
		taken = err == nil && message.To == l.actor && (message.Status == model.StatusContextEmitted || message.AcknowledgedAt != "")
		return nil
	})
	return taken
}

// RejectHint records an invalid or stale wake attempt without exposing it to the model.
func (l *Lease) RejectHint(err error) {
	l.store.logEvent(slog.LevelDebug, "listener.hint_rejected", eventData{Actor: l.actor, Err: err})
}

// WakeEmitted records a wake notification written for a validated message.
func (l *Lease) WakeEmitted(messageID string) {
	l.wakeID, l.wakePrinted = messageID, true
	if cyclePolicy(l.store, l.kind) != nil {
		err := l.store.locked(func() error {
			current, err := l.store.session(l.actor)
			if err != nil || !l.owns(current) {
				return err
			}
			return l.recordCompletedWake(&current)
		})
		leaveDeliveryAvailable(l.store, l.actor, err)
	}
	l.store.logEvent(slog.LevelInfo, "listener.wake_emitted", eventData{Actor: l.actor, MessageID: messageID, Generation: l.gen})
}

// releaseListenerLease drops the persisted lease. A process that still holds
// the lifetime lock is fenced: owns requires the record to name its lease, so
// that process cannot confirm, validate, or clear the record.
func releaseListenerLease(v *model.Session) {
	v.Listener = nil
}

// Close clears the lease record only while it still records this lease's ID,
// generation and endpoint, then releases the lifetime lock either way. It is
// idempotent; cause is the listener's exit error.
func (l *Lease) Close(cause error) {
	if l.closed {
		return
	}
	l.closed = true
	if l.endpoint != nil {
		err := l.store.locked(func() error {
			current, err := l.store.session(l.actor)
			if err != nil {
				return err
			}
			if !l.owns(current) {
				return nil
			}
			recordErr := l.recordCompletedWake(&current)
			releaseListenerLease(&current)
			return errors.Join(recordErr, l.store.saveSession(current))
		})
		if err != nil {
			l.store.logEvent(slog.LevelWarn, "listener.cleanup_failed", eventData{Actor: l.actor, Err: err})
		}
	}
	_ = platform.Unlock(l.fd) // Closing the descriptor also releases the lock.
	_ = platform.CloseLockFile(l.fd)
	if l.release != nil {
		l.release()
	}
	level, event := slog.LevelInfo, "listener.stopped"
	if !l.confirmed {
		event = "listener.start_failed"
	}
	if cause != nil {
		level = slog.LevelWarn
	}
	l.store.logEvent(level, event, eventData{Actor: l.actor, Err: cause})
}
