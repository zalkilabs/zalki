package bus

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/fsutil"
	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/statefile"
)

// A client that cannot pass a capability to its helper gets an offer instead.
// The client's own hook writes a one-use record for the chat; the helper that
// the chat starts takes it once, with the conversation id from its own
// environment. So no secret is on a command line or on the screen.
const (
	listenOffersDir = "listen-records"
	listenOfferTTL  = 10 * time.Minute
	maxListenOffers = 64
	// maxOffersPerOwner keeps the chats of one client process from using up the
	// room of the chats of the others.
	maxOffersPerOwner = 8
)

func listenOfferPath(dir, actor string) string {
	sum := sha256.Sum256([]byte(actor))
	return filepath.Join(dir, listenOffersDir, hex.EncodeToString(sum[:16])+".json")
}

// listenOffer is what a hook leaves for the listener of one chat. It names the
// client process that the chat runs under; the listener must sit under that same
// process. It has no schema field.
type listenOffer struct {
	callRecord
	OwnerPID   int    `json:"owner_pid"`
	OwnerStart string `json:"owner_start"`
	// SecretHash is the sha256 (hex) of the start code of an offer that only a helper holding that code
	// may take. It is set only by IssueListenNonce; an offer without it (every offer of RecordListenOffer)
	// encodes as it always did.
	SecretHash string `json:"secret_hash,omitempty"`
}

func offerOwner(o listenOffer) *model.ProcessRef {
	return &model.ProcessRef{PID: o.OwnerPID, Start: o.OwnerStart}
}

// RecordListenOffer is for the client's hook. It stores that the live session
// actor may start its listener, for ten minutes and for one take. It is refused
// for a client that does not take a listener, for a chat with no recorded owner
// process, and for a hook that does not run under that owner. Nothing the model
// can reach calls it: it has no command and no tool.
func (s Store) RecordListenOffer(actor string) error {
	current, err := s.session(actor)
	if err != nil {
		return actorLookupError(actor, err)
	}
	if current.Retired {
		return model.NewError(model.CodeUnavailable, "session is retired; registration is required")
	}
	if err := requireListenerKind(s, current); err != nil {
		return err
	}
	if !isOwnerProcess(current.Owner, observeCallerOwner(s, current.Kind)) {
		return model.NewError(model.CodeUnauthorized, "the offer to start the listener must come from the client process that the chat runs under")
	}
	return writeListenOffer(s, current, "")
}

// writeListenOffer stores the one offer of a chat, for ten minutes and for one take, and replaces the
// chat's own earlier offer. secretHash is empty for an offer that the conversation id alone may take.
func writeListenOffer(s Store, current model.Session, secretHash string) error {
	actor := current.ID
	dir := filepath.Join(s.dir, listenOffersDir)
	if err := privateDir(dir); err != nil {
		return err
	}
	// A renewed offer replaces the chat's own file, so it needs no room of its own.
	room := maxListenOffers
	if _, err := os.Stat(listenOfferPath(s.dir, actor)); err == nil {
		room++
	}
	trimRecords(dir, time.Now(), listenOfferTTL, room)
	trimOffersOfOwner(dir, *current.Owner, listenOfferPath(s.dir, actor), maxOffersPerOwner)
	record := listenOffer{
		callRecord: callRecord{Actor: actor, Generation: current.Generation, ExpiresAt: time.Now().Add(listenOfferTTL).UTC().Format(time.RFC3339Nano)},
		OwnerPID:   current.Owner.PID, OwnerStart: current.Owner.Start, SecretHash: secretHash,
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(listenOfferPath(s.dir, actor), append(encoded, '\n'))
}

// IssueListenNonce is for a chat that proves itself with its own capability and whose client cannot
// show a helper its ancestry. It stores the chat's one offer with the hash of a new start code and returns
// the code, once; only a helper that presents the code can take that offer. It is refused for a wrong
// capability, a retired chat, a client that does not take a listener, and a chat with no recorded owner
// process. The code is never logged and never in an error.
func (s Store) IssueListenNonce(actor, key string) (nonce string, err error) {
	var current model.Session
	err = s.locked(func() error {
		var err error
		if current, err = s.authenticate(actor, key); err != nil {
			return err
		}
		nonce, err = offerWithNonce(s, current)
		return err
	})
	return nonce, err
}

// offerWithNonce stores the offer of a chat with the hash of a new start code. The caller holds the lock.
func offerWithNonce(s Store, current model.Session) (string, error) {
	if err := requireListenerKind(s, current); err != nil {
		return "", err
	}
	if current.Owner == nil {
		return "", model.NewError(model.CodeUnavailable, "the process of this chat is not known; it cannot start a listener yet")
	}
	nonce := newID()
	if err := writeListenOffer(s, current, nonceHash(nonce)); err != nil {
		return "", err
	}
	return nonce, nil
}

// IssueListenNonce makes the start code for the chat that shows its key (the listen tool).
func (s *Service) IssueListenNonce(actor, key string) (string, error) {
	return s.Store.IssueListenNonce(actor, key)
}

// OfferListenNonce is IssueListenNonce for the chat of a hook: the hook runs for one registered chat and has
// no capability to show, so the adapter's handler asks for the code for its own chat only.
func (h hookRuntime) OfferListenNonce() (nonce string, err error) {
	if h.actor == "" {
		return "", model.NewError(model.CodeUnauthorized, "hook operation must use its bound session")
	}
	err = h.store.locked(func() error {
		current, ok, err := lifecycleSessionForHook(h)
		if err != nil || !ok {
			return errors.Join(err, model.NewError(model.CodeNotFound, "the chat of this hook is not registered"))
		}
		if current.Retired {
			return model.NewError(model.CodeUnavailable, "session is retired; registration is required")
		}
		nonce, err = offerWithNonce(h.store, current)
		return err
	})
	return nonce, err
}

// nonceHash is the hash of a start code, as stored in an offer.
func nonceHash(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

// nonceMatches says whether the offer holds the hash of this start code.
func nonceMatches(offer listenOffer, nonce string) bool {
	return offer.SecretHash != "" && subtle.ConstantTimeCompare([]byte(offer.SecretHash), []byte(nonceHash(nonce))) == 1
}

// peekListenOffer reads the chat's offer without taking it. A missing or unreadable file is the same
// answer as no offer.
func peekListenOffer(s Store, actor string) (listenOffer, error) {
	var offer listenOffer
	raw, err := statefile.ReadBytes(listenOfferPath(s.dir, actor), callRecordSize)
	if err != nil || statefile.DecodeStrictRecordJSON(raw, &offer) != nil || offer.Actor != actor {
		return offer, model.NewError(model.CodeUnauthorized, "this chat has no offer to start the listener: the chat offers it itself, once")
	}
	return offer, nil
}

// AcquireListenerLeaseByConversation takes the chat's one-use offer and the
// lifetime lock of its listener. The chat is kind plus its native conversation
// id. The lease proves itself with an in-memory proof, like a running tool call:
// the proof is valid only while this lease lives, only for the generation that
// was offered, and it never reaches a file or the model. An offer that holds a
// start code is not taken here: it is for AcquireListenerLeaseByNonce.
func (s Store) AcquireListenerLeaseByConversation(kind, conversationID string) (lease *Lease, err error) {
	actor := kind + ":" + conversationID
	defer func() { logListenerStartFailure(s, actor, err) }()
	if !validCallID(conversationID) {
		return nil, model.NewError(model.CodeInvalidInput, "conversation id is empty, too long or has a control character")
	}
	if s.grants == nil {
		return nil, model.NewError(model.CodeInternal, "this store does not issue proofs")
	}
	// An offer with a start code is refused before anything else touches it.
	if offer, peekErr := peekListenOffer(s, actor); peekErr == nil && offer.SecretHash != "" {
		return nil, errStartCodeNeeded
	}
	// A helper that does not run under the chat's client process is refused before
	// the offer is touched, so it cannot use the offer up.
	if err = checkListenerCaller(s, actor, observeCallerOwner(s, kind)); err != nil {
		return nil, err
	}
	record, err := takeListenOffer(s, actor)
	if err != nil {
		return nil, err
	}
	// A second line: the offer was replaced by one with a start code between the look and the take.
	if record.SecretHash != "" {
		return nil, errStartCodeNeeded
	}
	return leaseFromOffer(s, actor, record, false)
}

// AcquireListenerLeaseByNonce is AcquireListenerLeaseByConversation for a client whose helper cannot show
// that it runs under the chat's client process (hooks and the model's commands share one process, and
// several chats can live in it). The chat is named by its native conversation id and bound by the start
// code of its offer: the offer is read first, the code is checked against the hash in it, and only then
// is the offer taken, so a wrong code does not use the offer up. The taken record is checked again,
// because the file can be replaced in between. The code never reaches a log or an error.
func (s Store) AcquireListenerLeaseByNonce(kind, conversationID, nonce string) (lease *Lease, err error) {
	actor := kind + ":" + conversationID
	defer func() { logListenerStartFailure(s, actor, err) }()
	if !validCallID(conversationID) {
		return nil, model.NewError(model.CodeInvalidInput, "conversation id is empty, too long or has a control character")
	}
	if !validCallID(nonce) {
		return nil, errWrongStartCode
	}
	if s.grants == nil {
		return nil, model.NewError(model.CodeInternal, "this store does not issue proofs")
	}
	if err = checkListenerKind(s, actor); err != nil {
		return nil, err
	}
	offer, err := peekListenOffer(s, actor)
	if err != nil {
		return nil, err
	}
	if !nonceMatches(offer, nonce) {
		return nil, errWrongStartCode
	}
	record, err := takeListenOffer(s, actor)
	if err != nil {
		return nil, err
	}
	if !nonceMatches(record, nonce) {
		return nil, errWrongStartCode
	}
	return leaseFromOffer(s, actor, record, true)
}

var (
	errStartCodeNeeded = model.NewError(model.CodeUnauthorized, "this offer needs its start code")
	errWrongStartCode  = model.NewError(model.CodeUnauthorized, "the start code is wrong, was used or has expired")
)

// leaseFromOffer turns an offer that was taken into a lease: the proof, the checks that the chat is
// still the one that was offered, and the lifetime lock.
func leaseFromOffer(s Store, actor string, record listenOffer, waitForRevoked bool) (*Lease, error) {
	proof, release := s.grants.add(record.callRecord)
	var v model.Session
	err := s.locked(func() error {
		var err error
		if current, lookup := s.session(actor); lookup == nil && current.Generation != record.Generation {
			return model.NewError(model.CodeUnauthorized, "the chat registered again after its offer; it offers the listener again at its next hook")
		}
		if v, err = s.authenticate(actor, proof); err != nil {
			return err
		}
		// The chat must still run under the client process that the offer names.
		if !isOwnerProcess(v.Owner, offerOwner(record)) {
			return model.NewError(model.CodeUnauthorized, "the chat runs under another client process than the offer names; it offers the listener again at its next hook")
		}
		return nil
	})
	if err != nil {
		release()
		return nil, err
	}
	take := takeListenerLock
	if waitForRevoked {
		take = takeListenerLockAfterRepair
	}
	lease, err := take(s, v, actor, proof, release)
	if err != nil {
		release()
		return nil, err
	}
	return lease, nil
}

// Wait for the previous helper to end, after a repair took its lease away: it checks its lease every second.
var (
	handoffWait = 5 * time.Second
	handoffStep = 100 * time.Millisecond
)

// takeListenerLockAfterRepair is takeListenerLock, with one difference. When the lock is held and the chat
// records no lease, the holder lost its lease to a repair and is about to end: the lock is tried again for a
// few seconds, and a refusal after that says so. When a lease is recorded the holder is a healthy helper, and
// the refusal is immediate, as before.
func takeListenerLockAfterRepair(s Store, v model.Session, actor, proof string, release func()) (*Lease, error) {
	lease, err := takeListenerLock(s, v, actor, proof, release)
	if err == nil || model.ErrorCodeOf(err) != model.CodeConflict || recordsLease(s, actor) {
		return lease, err
	}
	for waited := time.Duration(0); waited < handoffWait; waited += handoffStep {
		time.Sleep(handoffStep)
		if recordsLease(s, actor) {
			return nil, err // Another helper took the lease meanwhile: that is a healthy one.
		}
		if lease, err = takeListenerLock(s, v, actor, proof, release); err == nil || model.ErrorCodeOf(err) != model.CodeConflict {
			return lease, err
		}
	}
	return nil, errors.Join(model.NewError(model.CodeConflict, "the previous wake helper has not ended yet"), agent.ErrHandoffPending)
}

// recordsLease says whether the chat's session records a listener lease now.
func recordsLease(s Store, actor string) bool {
	recorded := false
	_ = s.readLocked(func() error {
		current, err := s.session(actor)
		recorded = err == nil && current.Listener != nil
		return nil
	})
	return recorded
}

// checkListenerKind refuses a chat that is not known or whose client takes no listener. Unlike
// checkListenerCaller it does not ask where the caller runs.
func checkListenerKind(s Store, actor string) error {
	return s.readLocked(func() error {
		v, err := s.session(actor)
		if err != nil {
			return actorLookupError(actor, err)
		}
		return requireListenerKind(s, v)
	})
}

// checkListenerCaller refuses a caller that is not under the chat's own client
// process, and a chat whose client takes no listener. It does not touch the offer.
func checkListenerCaller(s Store, actor string, caller *model.ProcessRef) error {
	return s.readLocked(func() error {
		v, err := s.session(actor)
		if err != nil {
			return actorLookupError(actor, err)
		}
		if err := requireListenerKind(s, v); err != nil {
			return err
		}
		if !isOwnerProcess(v.Owner, caller) {
			return model.NewError(model.CodeUnauthorized, "the listener must run under the client process that the chat runs under")
		}
		return nil
	})
}

// takeListenOffer takes the chat's one-use offer.
func takeListenOffer(s Store, actor string) (listenOffer, error) {
	record, err := takeRecord(listenOfferPath(s.dir, actor), listenOfferTTL, func(o listenOffer) string { return o.ExpiresAt })
	switch {
	case errors.Is(err, errRecordExpired):
		return record, model.NewError(model.CodeUnauthorized, "the offer to start the listener has expired; the chat offers it again at its next hook")
	case err != nil:
		return record, model.NewError(model.CodeUnauthorized, "this chat has no offer to start the listener; its next hook leaves a new one")
	case record.Actor != actor:
		return record, model.NewError(model.CodeUnauthorized, "the offer to start the listener belongs to another chat")
	}
	return record, nil
}

// trimOffersOfOwner keeps room for one more offer of the client process owner:
// the oldest offers of that process go until fewer than limit remain. The chat's
// own file (path) is not counted, because the new offer replaces it. Offers of
// other client processes are never removed here.
func trimOffersOfOwner(dir string, owner model.ProcessRef, path string, limit int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type aged struct {
		path string
		mod  time.Time
	}
	var mine []aged
	for _, entry := range entries {
		file := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || file == path || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := statefile.ReadBytes(file, callRecordSize)
		var offer listenOffer
		if err == nil && statefile.DecodeStrictRecordJSON(raw, &offer) == nil && offer.OwnerPID == owner.PID && offer.OwnerStart == owner.Start {
			mine = append(mine, aged{file, info.ModTime()})
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].mod.Before(mine[j].mod) })
	for len(mine) >= limit {
		_ = os.Remove(mine[0].path)
		mine = mine[1:]
	}
}

// offeredDir keeps one small record per chat that says for which registration
// and in which client process the helper was offered. The chat is asked in words
// once for each registration and client process, so a refusal is not asked again
// in the same process, and a chat that comes back in a new process (it was
// closed and opened again) is asked once more. The one-use offer for the helper
// itself is renewed quietly by later hooks while no helper runs, so that the
// command can still be started by hand, for example after a refusal or a slow
// answer.
const (
	offeredDir     = "listen-offered"
	offeredKeep    = 30 * 24 * time.Hour
	maxOfferedFile = 256
)

func offeredPath(dir, actor string) string {
	sum := sha256.Sum256([]byte(actor))
	return filepath.Join(dir, offeredDir, hex.EncodeToString(sum[:16])+".json")
}

// offeredRecord is what the chat's record of a past offer holds. It has no
// schema field. A record from an earlier build has no owner fields: it never
// matches a recorded owner, so the chat is asked once more and then the record
// is replaced.
type offeredRecord struct {
	Generation string `json:"generation"`
	OwnerPID   int    `json:"owner_pid"`
	OwnerStart string `json:"owner_start"`
}

// offeredFor says whether the chat was already offered the helper in this
// registration and under this client process (the same pid and the same start
// time). A record that cannot be read counts as "not offered".
func offeredFor(s Store, actor, generation string, owner model.ProcessRef) bool {
	raw, err := statefile.ReadBytes(offeredPath(s.dir, actor), callRecordSize)
	var record offeredRecord
	return err == nil && statefile.DecodeStrictRecordJSON(raw, &record) == nil &&
		record.Generation == generation && record.OwnerPID == owner.PID && record.OwnerStart == owner.Start
}

// markOffered records that the chat was offered the helper in this registration
// and under this client process. A failure is not an error: the chat is then
// offered once more at most.
func markOffered(s Store, actor, generation string, owner model.ProcessRef) {
	dir := filepath.Join(s.dir, offeredDir)
	if privateDir(dir) != nil {
		return
	}
	trimRecords(dir, time.Now(), offeredKeep, maxOfferedFile)
	encoded, err := json.Marshal(offeredRecord{Generation: generation, OwnerPID: owner.PID, OwnerStart: owner.Start})
	if err == nil {
		_ = fsutil.WriteAtomic(offeredPath(s.dir, actor), append(encoded, '\n'))
	}
}

// OfferListener is for a client's hook: it leaves the chat's one-use offer when
// the chat should be asked to start its helper, and says so, once for each
// registration and client process. In the rest of that time it renews the offer
// without saying so. Nothing is offered while the chat's helper runs, and
// nothing while the chat has no recorded client process. It never fails the
// hook: when there is nothing to offer, or the offer is refused, it says no.
func (h hookRuntime) OfferListener() agent.ListenerOffer {
	var nothing bool
	var generation string
	var owner model.ProcessRef
	err := h.store.readLocked(func() error {
		v, err := h.store.session(h.actor)
		if err != nil {
			return err
		}
		nothing = v.Retired || v.Owner == nil || listeners(h.store).listenerStatus(v) == model.ListenerRunning
		generation = v.Generation
		if v.Owner != nil {
			owner = *v.Owner
		}
		return nil
	})
	if err != nil || nothing {
		return agent.ListenerOffer{}
	}
	if offeredFor(h.store, h.actor, generation, owner) {
		_ = h.store.RecordListenOffer(h.actor) // renewed without a word to the chat
		return agent.ListenerOffer{}
	}
	if h.store.RecordListenOffer(h.actor) != nil {
		return agent.ListenerOffer{}
	}
	markOffered(h.store, h.actor, generation, owner)
	return agent.ListenerOffer{Offered: true, ConfigFile: h.store.configFile, StateDir: h.store.dir}
}
