package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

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
		OwnerPID:   current.Owner.PID, OwnerStart: current.Owner.Start,
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(listenOfferPath(s.dir, actor), append(encoded, '\n'))
}

// AcquireListenerLeaseByConversation takes the chat's one-use offer and the
// lifetime lock of its listener. The chat is kind plus its native conversation
// id. The lease proves itself with an in-memory proof, like a running tool call:
// the proof is valid only while this lease lives, only for the generation that
// was offered, and it never reaches a file or the model.
func (s Store) AcquireListenerLeaseByConversation(kind, conversationID string) (lease *Lease, err error) {
	actor := kind + ":" + conversationID
	defer func() { logListenerStartFailure(s, actor, err) }()
	if !validCallID(conversationID) {
		return nil, model.NewError(model.CodeInvalidInput, "conversation id is empty, too long or has a control character")
	}
	if s.grants == nil {
		return nil, model.NewError(model.CodeInternal, "this store does not issue proofs")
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
	proof, release := s.grants.add(record.callRecord)
	var v model.Session
	err = s.locked(func() error {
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
	lease, err = takeListenerLock(s, v, actor, proof, release)
	if err != nil {
		release()
		return nil, err
	}
	return lease, nil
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
		return record, model.NewError(model.CodeUnauthorized, "this chat has no offer to start the listener: the chat offers it itself, once")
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
