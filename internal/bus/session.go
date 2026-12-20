package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func (s Store) sessionID(kind, id string) (string, error) {
	if _, err := s.registry.Lookup(kind); err != nil {
		return "", err
	}
	native, err := canonicalNativeID(id)
	if err != nil {
		return "", err
	}
	if uuid, err := model.UUID(native); err == nil {
		return kind + ":" + uuid, nil
	}
	return kind + ":" + derivedID("zalki/native/v1", kind, native), nil
}

// sessionRecordPath validates a canonical address without requiring its adapter.
// Cleanup can inspect the existence of a removed adapter's record safely.
func (s Store) sessionRecordPath(id string) (string, error) {
	if err := model.ValidateSessionAddress(id); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, "sessions", strings.ReplaceAll(id, ":", "_")+".json"), nil
}

func (s Store) sessionPath(id string) (string, error) {
	path, err := s.sessionRecordPath(id)
	if err != nil {
		return "", err
	}
	kind, _, _ := strings.Cut(id, ":")
	if _, err := s.registry.Lookup(kind); err != nil {
		return "", err
	}
	return path, nil
}

func (s Store) session(id string) (model.Session, error) {
	record, _, err := readSessionEvidence(s, id)
	return record, err
}

func (s Store) saveSession(v model.Session) error {
	return saveSessionFor(s, v, "")
}

func (s Store) Register(kind, id, cwd string, endpoint *model.Endpoint) (model.Session, string, error) {
	session, key, err := s.register(kind, id, cwd, endpoint, false)
	return session, key, err
}

// register is registerSession with the two rules of a plain registration and of
// a compaction.
func (s Store) register(kind, id, cwd string, endpoint *model.Endpoint, compact bool) (model.Session, string, error) {
	rule := keepNever
	if compact {
		rule = keepAlways
	}
	session, key, _, err := registerSession(s, kind, id, cwd, endpoint, rule)
	return session, key, err
}

// keepRule says when a registration keeps the generation of the chat it
// replaces: never, always (a compaction), always with its credential, or when
// the earlier process is gone.
type keepRule int

const (
	keepNever keepRule = iota
	keepAlways
	keepUnlessLive
	// keepWithCredential is keepAlways that also keeps the credential of the chat it keeps.
	keepWithCredential
)

// Compaction refreshes the model's private capability without replacing the
// receiving registration. Its native queue still belongs to that registration.
// A resume or a start of a known chat does the same when its earlier process
// is not known to run. Explicit registration creates a new generation. The
// result says whether the registration was kept.
func registerSession(s Store, kind, id, cwd string, endpoint *model.Endpoint, rule keepRule, initialization ...agent.HookInput) (model.Session, string, bool, error) {
	return registerSessionWith(s, kind, id, cwd, endpoint, registrationChange{rule: rule}, initialization...)
}

type registrationChange struct {
	rule  keepRule
	owner *model.ProcessRef
}

func registerSessionWith(s Store, kind, id, cwd string, endpoint *model.Endpoint, change registrationChange, initialization ...agent.HookInput) (model.Session, string, bool, error) {
	session, key, err := newRegistration(s, kind, id, cwd, endpoint, initialization...)
	if err != nil {
		return session, "", false, err
	}
	full, native := session.ID, session.NativeID
	preserved := false
	err = s.locked(func() error {
		if err := replaceFence(s, full); err != nil {
			return err
		}
		current, err := s.session(full)
		exists := err == nil
		if err := registrationReadError(current, native, err); err != nil {
			return err
		}
		compact := keepsRegistration(s, change.rule, exists, current, session)
		if err := checkRegistrationAllowed(s, current, session, exists, change.rule.keepsAlways() && exists, len(initialization) > 0); err != nil {
			return err
		}
		if err := retainSessionPluginPolicy(s, current, &session, compact, exists); err != nil {
			return err
		}
		if compact && exists && !current.Retired {
			preserved = true
			keepRegistrationFor(change.rule, &session, current)
		}
		if change.rule == keepWithCredential {
			session.Owner = credentialRegistrationOwner(s, session.Kind, change.owner)
		}
		admission, err := prepareRegistrationAdmission(s, &session, current, preserved)
		if err != nil {
			return err
		}
		if err := settleRegistrationApproval(s, &session, current, preserved, exists); err != nil {
			return err
		}
		return publishRegistration(s, &session, current, preserved, change, admission)
	})
	if err != nil {
		return session, "", false, err
	}
	return session, key, preserved, nil
}

// publishRegistration binds the owner and listener of a credential-keeping
// chat in one session write. An earlier helper cannot arm using the new record.
func publishRegistration(s Store, session *model.Session, previous model.Session, preserved bool, change registrationChange, admission admissionRegistration) error {
	if change.rule == keepWithCredential && preserved {
		session.Listener = retainedRegistrationListener(s, previous, session.Owner)
		if err := prepareCredentialListenerCycle(s, previous, *session); err != nil {
			return err
		}
	}
	if err := saveSessionFor(s, *session, model.CauseRegister); err != nil {
		return err
	}
	if change.rule == keepWithCredential && !preserved {
		initializeListenerCycle(s, previous, *session, true)
	}
	settleRegisteredMessages(s, *session, preserved)
	if err := completeRegistrationAdmission(s, *session, admission); err != nil {
		return admissionFailure("registration_completion", err)
	}
	s.logEvent(slog.LevelInfo, "session.registered", eventData{Actor: session.ID, Agent: session.Kind, Generation: session.Generation, State: session.State, Reused: preserved})
	return nil
}

func credentialRegistrationOwner(s Store, kind string, named *model.ProcessRef) *model.ProcessRef {
	if owner := s.acceptedOwner(kind, named); owner != nil {
		return owner
	}
	return s.acceptedOwner(kind, observeCallerOwner(s, kind))
}

// retainedRegistrationListener checks the live lease of this registration
// against the verified incoming owner. The caller holds the journal lock.
func retainedRegistrationListener(s Store, current model.Session, owner *model.ProcessRef) *model.ListenerLease {
	if current.Listener == nil || !isOwnerProcess(current.Owner, owner) || listeners(s).listenerStatus(current) != model.ListenerRunning {
		return nil
	}
	return current.Listener
}

// keepsRegistration says whether a start with this rule keeps the registration
// of the chat that exists.
func keepsRegistration(s Store, rule keepRule, exists bool, current, next model.Session) bool {
	return rule.keepsAlways() || (rule == keepUnlessLive && exists && earlierProcessGone(s, current, next))
}

// settleReplaced settles the messages held for the permission prompt of a
// registration that a new one replaces, and returns what could not be settled.
func settleReplaced(s Store, current model.Session) (int, error) {
	return approvals(s).settleApprovalQueue(current.ID, "destination registration changed before delivery", current.ApprovalHeld)
}

// keepsAlways says whether the rule keeps the registration of a chat that is registered and not retired,
// whether or not its earlier process runs.
func (r keepRule) keepsAlways() bool { return r == keepAlways || r == keepWithCredential }

// keepRegistrationFor keeps the registration as the rule asks. For keepWithCredential the chat stays as it
// is: its credential and its working directory too (the name is kept by keepRegistration, and a start does
// not rename a chat it keeps: see startSession). Every other rule gives the chat a fresh credential and
// takes the working directory of the start.
func keepRegistrationFor(rule keepRule, session *model.Session, current model.Session) {
	keepRegistration(session, current)
	if rule == keepWithCredential {
		session.KeyHash, session.CWD = current.KeyHash, current.CWD
	}
}

// keepRegistration gives a new registration what the one it keeps had: its
// generation, name, owner, state, adapter state, held count and task.
func keepRegistration(session *model.Session, current model.Session) {
	session.Generation = current.Generation
	session.Name, session.NameSource = current.Name, current.NameSource
	session.Owner = current.Owner
	session.State = current.State
	session.AdapterState = current.AdapterState
	session.ApprovalHeld = current.ApprovalHeld
	session.Task = current.Task
}

// earlierProcessGone says whether a chat that starts again may keep the
// registration of the earlier start: the record is not retired, it is the same
// profile, and the earlier process is not known to run.
func earlierProcessGone(s Store, current, next model.Session) bool {
	if current.Retired || (next.NativeConfigDir != "" && current.NativeConfigDir != next.NativeConfigDir) {
		return false
	}
	return s.sessionLiveness(current) != model.LivenessAlive
}

// All creation paths share this initialization boundary. Future per-session
// policy fields must be initialized here before any registration is published.
func newRegistration(s Store, kind, id, cwd string, endpoint *model.Endpoint, initialization ...agent.HookInput) (model.Session, string, error) {
	var session model.Session
	full, err := s.sessionID(kind, id)
	if err != nil {
		return session, "", err
	}
	if !filepath.IsAbs(cwd) {
		return session, "", model.NewError(model.CodeInvalidInput, "working directory must be absolute")
	}
	adapter, err := s.registry.Lookup(kind)
	if err != nil {
		return session, "", err
	}
	root, err := registrationConfigRoot(adapter)
	if err != nil {
		return session, "", err
	}
	if adapter.ReceiveCapabilities(model.Session{}).RequiresEndpoint && endpoint == nil {
		return session, "", fmt.Errorf("%s registration requires its own socket", adapter.Descriptor().Label)
	}
	key := newID() + newID()
	hash := sha256.Sum256([]byte(key))
	native, _ := canonicalNativeID(id)
	session = model.Session{Schema: recordSchema, NativeID: native, ID: full, Kind: kind, CWD: cwd, Generation: newID(), State: model.StateReady, UpdatedAt: model.Timestamp(), Endpoint: endpoint, KeyHash: hex.EncodeToString(hash[:]), NativeConfigDir: root}
	session.AdapterState, err = s.decodeAdapterState(kind, agent.StateInput{})
	if err != nil {
		return session, "", err
	}
	session.PluginPolicy, err = initialSessionPluginPolicy(session.ID)
	if err != nil {
		return session, "", err
	}
	session.Receive = adapter.ReceiveCapabilities(session)
	if len(initialization) > 0 {
		initializeHookRegistration(s, kind, initialization[0], &session)
	}
	return session, key, nil
}

// sessionStartHint tells an agent where its current credentials are.
const sessionStartHint = "use the actor and capability from your newest SessionStart Zalki context; older capabilities are void"

func (s Store) authenticate(id, key string) (model.Session, error) {
	if err := replaceFence(s, id); err != nil {
		return model.Session{}, err
	}
	current, err := s.session(id)
	if err != nil {
		return current, actorLookupError(id, err)
	}
	if current.Retired {
		return current, model.NewError(model.CodeUnavailable, "session is retired; registration is required")
	}
	if s.sessionLiveness(current) == model.LivenessExited {
		return current, model.NewError(model.CodeUnavailable, "registered owner process has exited; resume or register the session again")
	}
	if !calls(s).proves(current, key) {
		if strings.HasPrefix(key, CallProofPrefix) {
			return current, model.NewError(model.CodeUnauthorized, "this call is no longer valid: the chat changed or the call ended; call the tool again")
		}
		return current, wrongCapabilityError{model.NewError(model.CodeUnauthorized, "wrong session capability; "+sessionStartHint)}
	}
	return current, nil
}

// wrongCapabilityError marks the refusal of a key that is not the chat's current one (not a call proof, not
// another kind of refusal). A client that has its own words for it asks IsWrongCapability.
type wrongCapabilityError struct{ error }

func (e wrongCapabilityError) Unwrap() error { return e.error }

// IsWrongCapability says whether err is the refusal of a key that is not the chat's current key.
func IsWrongCapability(err error) bool {
	var wrong wrongCapabilityError
	return errors.As(err, &wrong)
}

// Update sets a session's state with no specific cause. Hook paths use
// updateSession with the cause of their hook event.
func (s Store) Update(id string, state model.SessionState, retire bool) error {
	return updateSession(s, id, state, retire, "")
}

func updateSession(s Store, id string, state model.SessionState, retire bool, cause model.EventCause, fences ...sessionFence) error {
	if !state.Valid() || (state == model.StateRetired) != retire {
		return model.NewError(model.CodeInvalidTransition, "invalid session state/retirement transition")
	}
	return s.locked(func() error {
		current, err := sessionUnderFence(s, id, fences...)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.Retired && !retire {
			return nil
		}
		previous := current.State
		if retire {
			retireSession(&current, "session_end")
		} else {
			current.State, current.UpdatedAt = state, model.Timestamp()
		}
		if err := saveSessionFor(s, current, cause); err != nil {
			return err
		}
		if previous != state {
			level := slog.LevelDebug
			if state == model.StateApproval || retire {
				level = slog.LevelInfo
			}
			s.logEvent(level, "session.state_changed", eventData{Actor: id, Generation: current.Generation, State: state})
		}
		return nil
	})
}

// sessions is called with the journal lock held. Native names are a read-only
// discovery view: they never change a session's routing identity or capability.
func (s Store) sessionsWithWarnings() ([]model.Session, int, error) {
	sessions := []model.Session{}
	rows, issues, err := s.scanSessions()
	if err != nil {
		return nil, 0, err
	}
	replaced := replacedIDs(s)
	for _, v := range rows {
		v.Liveness = s.sessionLiveness(v)
		if !v.Retired && v.Liveness != model.LivenessExited && !replaced[v.ID] {
			v.KeyHash = ""
			sessions = append(sessions, v)
		}
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].ID < sessions[j].ID })
	s.nativeNames(sessions)
	for i := range sessions {
		adapter, err := s.registry.Lookup(sessions[i].Kind)
		if err != nil {
			return nil, 0, err
		}
		sessions[i].Receive = adapter.ReceiveCapabilities(sessions[i])
		sessions[i].NativeConfigDir = ""
		sessions[i].AdapterState = nil
		sessions[i].PluginPolicy = nil
		sessions[i].Listener = nil
		sessions[i].NativeID = ""
	}
	return sessions, len(issues), nil
}

func (s Store) sessions() ([]model.Session, error) {
	sessions, _, err := s.sessionsWithWarnings()
	return sessions, err
}

func (s Store) List() ([]model.Session, error) {
	sessions, _, err := s.ListWithWarnings()
	return sessions, err
}

// ListWithWarnings keeps the original row shape and reports skipped records once.
func (s Store) ListWithWarnings() ([]model.Session, int, error) {
	var sessions []model.Session
	var skipped int
	err := s.readLocked(func() error {
		var err error
		sessions, skipped, err = s.sessionsWithWarnings()
		return err
	})
	return sessions, skipped, err
}

// retireSession clears all active state, including any listener generation fence.
func retireSession(v *model.Session, reason string) {
	v.Retired, v.State, v.RetiredReason, v.Task, v.UpdatedAt = true, model.StateRetired, reason, "", model.Timestamp()
	releaseListenerLease(v)
}

// actorLookupError replaces a raw lookup failure of the calling actor with the
// fix. It names no file path and keeps the code the caller already saw.
func actorLookupError(id string, err error) error {
	if model.ValidateSessionAddress(id) != nil {
		return model.NewError(model.CodeInvalidIdentity, "actor must be the complete kind:UUID; %s", sessionStartHint)
	}
	if errors.Is(err, os.ErrNotExist) {
		return model.NewError(model.CodeNotFound, "unknown actor; %s", sessionStartHint)
	}
	return err
}

func settleRegistrationApproval(s Store, session *model.Session, current model.Session, preserved, exists bool) error {
	if preserved || !exists {
		return nil
	}
	held, err := settleReplaced(s, current)
	session.ApprovalHeld = held
	return err
}
