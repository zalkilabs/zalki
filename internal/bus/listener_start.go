package bus

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// A start identifies the exact offer seen before waiting. Only its named
// predecessor (or a revoked lease) may delay it. It never evicts a listener.
type codedListenerStart struct {
	offer                listenOffer
	cycleID, predecessor string
}

var (
	handoffWait = 5 * time.Second
	handoffStep = 100 * time.Millisecond
)

func prepareCodedStart(s Store, current model.Session, offer listenOffer) (codedListenerStart, error) {
	r := boundListenerCycle(s, current)
	next, err := cycleForStart(s, current, r, offer)
	return codedListenerStart{offer: offer, cycleID: r.CycleID, predecessor: next.Predecessor}, err
}

func (a codedListenerStart) lock(s Store, v model.Session, proof string, release func()) (*Lease, error) {
	for deadline := time.Now().Add(handoffWait); ; {
		l, err := takeListenerLock(s, v, v.ID, proof, release)
		if err == nil || model.ErrorCodeOf(err) != model.CodeConflict {
			return l, err
		}
		if err := a.canWait(s); err != nil {
			return nil, err
		}
		if !time.Now().Before(deadline) {
			return nil, errors.Join(model.NewError(model.CodeConflict, "the previous wake helper has not ended yet"), agent.ErrHandoffPending)
		}
		time.Sleep(handoffStep)
	}
}

func (a codedListenerStart) canWait(s Store) error {
	return s.readLocked(func() error {
		current, err := s.session(a.offer.Actor)
		if err != nil {
			return err
		}
		if l := current.Listener; l != nil && (l.ID != a.predecessor || l.Generation != a.offer.Generation) {
			return model.NewError(model.CodeConflict, "this conversation already has a listener; keep its original native task")
		}
		return a.checkOffer(s, current)
	})
}

func (a codedListenerStart) checkOffer(s Store, current model.Session) error {
	o, err := peekListenOffer(s, current.ID)
	if err != nil {
		return err
	}
	if o != a.offer || current.Generation != o.Generation || !isOwnerProcess(current.Owner, offerOwner(o)) ||
		boundListenerCycle(s, current).CycleID != a.cycleID {
		return model.NewError(model.CodeConflict, "another listener start replaced this one")
	}
	return nil
}

// Under both locks, recheck the offer and the registration before taking the
// one-use file. Losing a race for the lifetime lock spends nothing.
func (a codedListenerStart) redeem(l *Lease) error {
	s := l.store
	return s.locked(func() error {
		current, err := authorizeListenOffer(s, l.actor, l.key, a.offer)
		if err != nil {
			return err
		}
		if err := a.checkOffer(s, current); err != nil {
			return err
		}
		r, err := cycleForStart(s, current, boundListenerCycle(s, current), a.offer)
		if err != nil {
			return err
		}
		taken, err := takeListenOffer(s, l.actor)
		if err != nil {
			return err
		}
		if taken != a.offer {
			return errWrongStartCode
		}
		if r.State == nil {
			return nil
		}
		r.LeaseID, r.Predecessor = l.id, ""
		l.cycleID = r.CycleID
		return saveListenerCycle(s, current, r)
	})
}

func (r listenerCycleRecord) issued(current model.Session, state json.RawMessage, hash string) listenerCycleRecord {
	if r.StartHash != "" {
		// An authenticated listen after a reply can start the next cycle directly.
		r = r.next(current, state)
	}
	r.State, r.StartHash = state, hash
	return r
}

// An older tool server can issue a valid code without updating the listener
// history. It can be redeemed only while this same cycle still permits setup.
func cycleForStart(s Store, current model.Session, r listenerCycleRecord, offer listenOffer) (listenerCycleRecord, error) {
	policy := cyclePolicy(s, current.Kind)
	if policy == nil {
		return listenerCycleRecord{}, nil
	}
	if r.State == nil {
		return r, model.NewError(model.CodeUnavailable, "the listener history is unavailable")
	}
	if r.StartHash == offer.SecretHash {
		if r.LeaseID != "" {
			return r, errWrongStartCode
		}
		return r, nil
	}
	if r.StartHash != "" && r.LeaseID == "" {
		return r, model.NewError(model.CodeConflict, "another listener start replaced this one")
	}
	next, err := policy.PrepareListenerStart(listenerView(s, current), false)
	if err != nil {
		return r, err
	}
	return r.issued(current, next, offer.SecretHash), nil
}

func (l *Lease) ownsCycle(current model.Session) bool {
	return boundListenerCycle(l.store, current).heldBy(l)
}

func (r listenerCycleRecord) heldBy(l *Lease) bool {
	return l.cycleID != "" && r.CycleID == l.cycleID && r.LeaseID == l.id
}
