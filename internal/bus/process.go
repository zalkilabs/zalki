package bus

import (
	"errors"
	"os"
	"syscall"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func processLiveness(ref *model.ProcessRef) model.Liveness { return probeProcess(ref, procwatch.Read) }

func probeProcess(ref *model.ProcessRef, read func(int) (procwatch.Info, error)) model.Liveness {
	if ref == nil || ref.PID <= 1 || ref.Start == "" {
		return model.LivenessUnknown
	}
	current, err := read(ref.PID)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return model.LivenessExited
	}
	if err != nil || current.Start == "" {
		return model.LivenessUnknown // Permission and inspection failures are not exit evidence.
	}
	if current.Start != ref.Start || current.UID != uint32(os.Getuid()) || current.Zombie { //nolint:gosec // G115: getuid returns a Unix uid_t, which fits uint32.
		return model.LivenessExited
	}
	return model.LivenessAlive
}

// Only trusted hooks supply process ownership; peer/model PIDs are not accepted.
func (s Store) nativeOwner(kind string) *model.ProcessRef {
	adapter, err := s.registry.Lookup(kind)
	if err != nil {
		return nil
	}
	if !s.tracksOwnProcess(kind) {
		return nil
	}
	return ownerFrom(adapter.Descriptor(), os.Getppid(), procwatch.Read)
}

func ownerFrom(adapter agent.AdapterDescriptor, pid int, read func(int) (procwatch.Info, error)) *model.ProcessRef {
	for range 32 {
		if pid <= 1 {
			break
		}
		p, err := read(pid)
		if err != nil || p.UID != uint32(os.Getuid()) { //nolint:gosec // G115: getuid returns a Unix uid_t, which fits uint32.
			break
		}
		for _, name := range adapter.ProcessNames {
			if p.Name == name {
				return &model.ProcessRef{PID: p.PID, Start: p.Start, Role: adapter.OwnerRole}
			}
		}
		if p.PPID == pid {
			break
		}
		pid = p.PPID
	}
	return nil
}

// rememberOwnerFor is rememberOwner for a start. When the adapter named an owner and it passes
// acceptedOwner, that owner is recorded instead of the parent-process lookup; in every other case
// (no owner named, or one that fails the check) it is exactly rememberOwner.
func (s Store) rememberOwnerFor(id, kind string, named *model.ProcessRef, fences ...sessionFence) error {
	if kind == "grok" {
		return s.rememberOwner(id, kind, true, fences...)
	}
	owner := s.acceptedOwner(kind, named)
	if owner == nil {
		return s.rememberOwner(id, kind, true, fences...)
	}
	return s.locked(func() error {
		v, err := sessionUnderFence(s, id, fences...)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		previous := v
		changed := false
		if v.Owner == nil || *v.Owner != *owner {
			v.Owner, changed = owner, true
		}
		if build := currentExecutable.loadedBuild; v.HookBuild != build {
			v.HookBuild, changed = build, true
		}
		if changed {
			return withRememberedAdmission(s, previous, &v, func() error { return s.saveSession(v) })
		}
		return nil
	})
}

// acceptedOwner returns a copy of an owner an adapter named, with the role of its client, when the
// adapter tracks its own process and the process exists now, belongs to this user, is not a zombie
// and has the named start fingerprint. Anything else is no owner.
func (s Store) acceptedOwner(kind string, named *model.ProcessRef) *model.ProcessRef {
	if named == nil || !s.tracksOwnProcess(kind) || processLiveness(named) != model.LivenessAlive {
		return nil
	}
	adapter, err := s.registry.Lookup(kind)
	if err != nil {
		return nil
	}
	return &model.ProcessRef{PID: named.PID, Start: named.Start, Role: adapter.Descriptor().OwnerRole}
}

// rememberOwner keeps the recorded owner process and hook build of a session up
// to date. Under the journal lock it does this, in this order: load the session
// (a missing one is not an error), update the owner if the session is not
// retired or this is a refresh, always update the hook build, and save only if
// something changed.
func (s Store) rememberOwner(id, kind string, refresh bool, fences ...sessionFence) error {
	return s.locked(func() error {
		v, err := sessionUnderFence(s, id, fences...)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		previous := v
		fresh := admissionFreshGuard{}
		changed := false
		if !v.Retired || refresh {
			if kind == "grok" {
				changed, err = refreshAdmissionHookOwner(s, &v, refresh, &fresh)
				if err != nil {
					return err
				}
			} else {
				changed = s.updateOwner(&v, kind, refresh)
			}
		}
		build := currentExecutable.loadedBuild
		if v.HookBuild != build {
			v.HookBuild, changed = build, true
		}
		if changed {
			return withRememberedAdmission(s, previous, &v, func() error { return s.saveSession(v) }, fresh)
		}
		return nil
	})
}

// updateOwner decides the owner of a session and reports whether it changed v.
// A shared helper or daemon is not this session, so an adapter that does not
// track its own process never gets an owner. Otherwise an owner is looked up
// when there is none or
// on refresh: a found one is recorded, and if none is found a refresh drops a
// recorded owner that has exited. A trusted new prompt proves resumed activity
// even when the OS cannot supply a replacement owner fingerprint.
func (s Store) updateOwner(v *model.Session, kind string, refresh bool) bool {
	if !s.tracksOwnProcess(kind) {
		return false
	}
	if v.Owner != nil && !refresh {
		return false
	}
	keeps := keepsLiveOwner(s, kind)
	// A client that keeps its live owner never gives a running owner up.
	if keeps && v.Owner != nil && processLiveness(v.Owner) != model.LivenessExited {
		return false
	}
	// Construction is preliminary; only the locked admission entry reads Grok
	// owner evidence. No guard may be written by this pre-publication constructor.
	if kind == "grok" {
		return false
	}
	owner := observeCallerOwner(s, kind)
	if owner != nil {
		v.Owner = owner
		return true
	}
	// A hook with no client above it does not clear the owner of such a client.
	if refresh && !keeps && processLiveness(v.Owner) == model.LivenessExited {
		v.Owner = nil
		return true
	}
	return false
}

// keepsLiveOwner says whether the client of kind declares that its hooks never
// move a chat away from a running owner process.
func keepsLiveOwner(s Store, kind string) bool {
	adapter, err := s.registry.Lookup(kind)
	return err == nil && adapter.Descriptor().Lifecycle.KeepsLiveOwner
}

// checkRegistrationAllowed runs the checks of a registration against the chat's
// current record: the compaction's config root, and, for a hook's registration,
// the owner rule.
func checkRegistrationAllowed(s Store, current, next model.Session, exists, keepsRoot, fromHook bool) error {
	if err := checkCompactConfigRoot(current, next, keepsRoot); err != nil {
		return err
	}
	if fromHook {
		return checkLiveOwnerKept(s, current, next, exists)
	}
	return nil
}

// checkLiveOwnerKept refuses a hook's registration of a chat that already has an
// owner, for a client that keeps its live owner: the hook must have a client
// process above it, and while the recorded owner still runs it must be that
// process. Called under the journal lock with the chat's current record.
func checkLiveOwnerKept(s Store, current, next model.Session, exists bool) error {
	if !exists || current.Retired || current.Owner == nil || !keepsLiveOwner(s, current.Kind) {
		return nil
	}
	if next.Owner == nil {
		return model.NewError(model.CodeConflict, "the chat already has a client process; a hook with no client process above it cannot register it again")
	}
	if processLiveness(current.Owner) != model.LivenessExited && !isOwnerProcess(current.Owner, next.Owner) {
		return model.NewError(model.CodeConflict, "the chat already belongs to another client process")
	}
	return nil
}
