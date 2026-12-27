package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

const listenerCyclesDir = "listener-cycles"
const cycleRecordBytes = 4096
const listenerCycleVersion = 2

type listenerCycleRecord struct {
	Version int             `json:"version"`
	Binding string          `json:"binding"`
	State   json.RawMessage `json:"state"`
	CycleID string          `json:"cycle_id"`
	// A text offer, its code and the helper that redeems it share one cycle.
	StartHash string `json:"start_hash,omitempty"`
	LeaseID   string `json:"lease_id,omitempty"`
	// Only this preceding lease may still be finishing when the new helper starts.
	Predecessor string `json:"predecessor,omitempty"`
}

func cyclePolicy(s Store, kind string) agent.ListenerCycleAdapter {
	if s.registry == nil {
		return nil
	}
	a, _ := s.registry.Lookup(kind)
	policy, _ := a.(agent.ListenerCycleAdapter)
	return policy
}

func cyclePath(s Store, actor string) string {
	sum := sha256.Sum256([]byte(actor))
	return filepath.Join(s.dir, listenerCyclesDir, hex.EncodeToString(sum[:])+".json")
}

// The binding uses registration and process evidence. Keys, peer text and
// mutable activity timestamps have no place in listener history.
func cycleBinding(v model.Session) string {
	if v.Owner == nil || v.Owner.PID <= 1 || v.Owner.Start == "" || v.Generation == "" {
		return ""
	}
	raw, _ := json.Marshal([]any{v.ID, v.Kind, v.Generation, v.NativeConfigDir, v.Owner.PID, v.Owner.Start})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func loadCycle(s Store, v model.Session) (listenerCycleRecord, error) {
	var record listenerCycleRecord
	path := cyclePath(s, v.ID)
	if err := fsutil.CheckPrivateDir(filepath.Dir(path)); err != nil {
		return record, err
	}
	raw, err := statefile.ReadBytes(path, cycleRecordBytes)
	if err != nil {
		return record, err
	}
	if statefile.DecodeStrictRecordJSON(raw, &record) != nil || !record.valid() {
		return listenerCycleRecord{}, statefile.ErrInvalidFile
	}
	return record, nil
}

func (r listenerCycleRecord) valid() bool {
	return r.Version == listenerCycleVersion && validCycleHash(r.Binding) && model.IsCanonicalUUID(r.CycleID) &&
		(r.StartHash == "" || validCycleHash(r.StartHash)) &&
		(r.LeaseID == "" || r.StartHash != "" && model.IsCanonicalUUID(r.LeaseID)) &&
		(r.Predecessor == "" || model.IsCanonicalUUID(r.Predecessor))
}

// The journal lock protects the transition from one offer to the next. A
// successor can wait only for the physical lease known to the prior cycle.
func (r listenerCycleRecord) next(current model.Session, state json.RawMessage) listenerCycleRecord {
	next := listenerCycleRecord{CycleID: newID(), State: state}
	if r.namesListener(current) {
		next.Predecessor = current.Listener.ID
	}
	return next
}

func (r listenerCycleRecord) namesListener(current model.Session) bool {
	l := current.Listener
	return l != nil && l.ID != "" && l.Generation == current.Generation && (l.ID == r.LeaseID || l.ID == r.Predecessor)
}

func validCycleHash(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == sha256.Size*2 && err == nil
}

// ListenerState supplies only checked state of this exact registration. A
// missing, foreign, newer or damaged file gives no permission to offer or re-arm.
func (h hookRuntime) ListenerState(v model.Session) json.RawMessage {
	return boundListenerCycle(h.store, v).State
}

func boundListenerCycle(s Store, v model.Session) listenerCycleRecord {
	policy := cyclePolicy(s, v.Kind)
	if policy == nil || v.Retired {
		return listenerCycleRecord{}
	}
	r, err := loadCycle(s, v)
	if err != nil || r.Binding != cycleBinding(v) || !policy.ValidListenerState(r.State) {
		return listenerCycleRecord{}
	}
	return r
}

func writeListenerState(s Store, v model.Session, next json.RawMessage) error {
	r := boundListenerCycle(s, v)
	r.State = next
	return saveListenerCycle(s, v, r)
}

func saveListenerCycle(s Store, v model.Session, r listenerCycleRecord) error {
	policy := cyclePolicy(s, v.Kind)
	r.Version, r.Binding = listenerCycleVersion, cycleBinding(v)
	if v.Retired || !r.valid() || policy == nil || !policy.ValidListenerState(r.State) {
		return model.NewError(model.CodeUnavailable, "the listener history cannot be updated")
	}
	path := cyclePath(s, v.ID)
	if err := privateDir(filepath.Dir(path)); err != nil {
		return err
	}
	raw, err := statefile.EncodeJSON(r, cycleRecordBytes)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, raw)
}

// prepareCredentialListenerCycle fences a preserved registration before
// transferring it to a verified owner. Owner loss itself is published by the
// caller with no lease; the old files cannot bind again before this cleanup.
func prepareCredentialListenerCycle(s Store, previous, current model.Session) error {
	policy := cyclePolicy(s, current.Kind)
	if policy == nil || current.Owner == nil || isOwnerProcess(previous.Owner, current.Owner) {
		return nil
	}
	hadBoundCycle := boundListenerCycle(s, previous).CycleID != ""
	if previous.Owner != nil {
		previous.Owner = nil
		releaseListenerLease(&previous)
		if err := s.saveSession(previous); err != nil {
			return err
		}
	}
	if err := removeListenerRecord(listenOfferPath(s.dir, current.ID)); err != nil {
		return err
	}
	if err := removeListenerRecord(cyclePath(s, current.ID)); err != nil {
		return err
	}
	if hadBoundCycle {
		return saveInitialListenerCycle(s, current, policy)
	}
	return nil
}

// removeListenerRecord makes the removal durable before the session changes.
// An absent file in an existing directory may be a previously unsynced removal.
func removeListenerRecord(path string) error {
	dir := filepath.Dir(path)
	if err := fsutil.CheckPrivateDir(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fsutil.SyncDir(dir)
}

// initializeListenerCycle runs during the fenced startup write. A load of a
// preserved registration in the same process cannot recreate lost history.
func initializeListenerCycle(s Store, previous, current model.Session, fresh bool) {
	policy := cyclePolicy(s, current.Kind)
	if policy == nil || current.Retired || cycleBinding(current) == "" {
		return
	}
	changedProcess := previous.Owner != nil && (previous.Owner.PID != current.Owner.PID || previous.Owner.Start != current.Owner.Start)
	if !fresh && !changedProcess {
		return
	}
	r, err := loadCycle(s, current)
	if err == nil && (r.Binding == cycleBinding(current) || !policy.ValidListenerState(r.State) ||
		!fresh && r.Binding != cycleBinding(previous)) {
		return
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return
	}
	leaveDeliveryAvailable(s, current.ID, saveInitialListenerCycle(s, current, policy))
}

func saveInitialListenerCycle(s Store, current model.Session, policy agent.ListenerCycleAdapter) error {
	initial := listenerCycleRecord{CycleID: newID(), State: policy.InitialListenerState()}
	return saveListenerCycle(s, current, initial)
}

// The journal lock also protects registration and new history. Remove the
// known retired registration's file before deleting the session so retries
// can finish a partial cleanup.
func removeRetiredListenerCycle(s Store, v model.Session) error {
	if cyclePolicy(s, v.Kind) == nil {
		return nil
	}
	r, err := loadCycle(s, v)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, statefile.ErrInvalidFile) {
		return nil
	}
	if err != nil || r.Binding != cycleBinding(v) {
		return err
	}
	return os.Remove(cyclePath(s, v.ID))
}

func listenerView(s Store, current model.Session) model.SessionView {
	v := viewOf(current)
	if policy := cyclePolicy(s, current.Kind); policy != nil {
		r := boundListenerCycle(s, current)
		v.ListenerState = r.State
		v.ListenerStartTaken = r.LeaseID != ""
		v.ListenerHandoff = r.namesListener(current)
		v.ListenerStartExpired = startCodeExpired(s, current.ID, r)
		v.ListenerRunning = current.Listener != nil && listeners(s).listenerStatus(current) == model.ListenerRunning
		recoverListenerResponse(s, current, policy, &v)
	}
	return v
}

func (h hookRuntime) changeListenerState(current model.Session, previous json.RawMessage, change agent.LifecycleChange) error {
	if change.ListenerState == nil {
		return nil
	}
	if change.RepairListener && h.event != "UserPromptSubmit" {
		return model.NewError(model.CodeInvalidTransition, "a manual listener repair needs a prompt")
	}
	if previous == nil && !change.RepairListener {
		return model.NewError(model.CodeUnavailable, "the listener history is unavailable")
	}
	r := boundListenerCycle(h.store, current)
	r.State = change.ListenerState
	if change.OfferListener || change.RepairListener || change.EndListener {
		r = r.next(current, change.ListenerState)
	}
	err := saveListenerCycle(h.store, current, r)
	if change.RepairListener {
		// The typed command can still repair the chat's identity when optional
		// listener history is unavailable.
		leaveDeliveryAvailable(h.store, current.ID, err)
		return nil
	}
	return err
}

// Optional listener history must never hold a normal acknowledgement, reply or
// session registration. Failed reservations, in contrast, return no start code.
func leaveDeliveryAvailable(s Store, actor string, err error) {
	if err != nil {
		s.logEvent(slog.LevelWarn, "listener.history_unavailable", eventData{Actor: actor})
	}
}
