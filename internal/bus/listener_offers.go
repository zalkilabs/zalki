package bus

import (
	"errors"
	"os"

	"github.com/zalkilabs/zalki/internal/model"
)

// Offer and acquisition policy uses the current Store view. A returned Lease,
// rather than this operation view, owns the live proof and lifetime lock.
func (q listenerLeases) recordOffer(actor string) error {
	s := q.store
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

func (q listenerLeases) issueNonce(actor, key string) (nonce string, err error) {
	s := q.store
	var current model.Session
	err = s.locked(func() error {
		var err error
		if current, err = s.authenticate(actor, key); err != nil {
			return err
		}
		nonce, err = q.offerWithNonce(current, false)
		return err
	})
	return nonce, err
}

func (q listenerLeases) acquireByConversation(kind, conversationID string) (lease *Lease, err error) {
	s := q.store
	actor := kind + ":" + conversationID
	defer func() { logListenerStartFailure(s, actor, err) }()
	if !validCallID(conversationID) {
		return nil, model.NewError(model.CodeInvalidInput, "conversation id is empty, too long or has a control character")
	}
	if !calls(s).issuesProofs() {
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
	return q.leaseFromOffer(actor, record)
}

func (q listenerLeases) acquireByNonce(kind, conversationID, nonce string) (lease *Lease, err error) {
	s := q.store
	actor := kind + ":" + conversationID
	defer func() { logListenerStartFailure(s, actor, err) }()
	if !validCallID(conversationID) {
		return nil, model.NewError(model.CodeInvalidInput, "conversation id is empty, too long or has a control character")
	}
	if !validCallID(nonce) {
		return nil, errWrongStartCode
	}
	if !calls(s).issuesProofs() {
		return nil, model.NewError(model.CodeInternal, "this store does not issue proofs")
	}
	record, err := peekListenOffer(s, actor)
	if err != nil {
		return nil, err
	}
	if !nonceMatches(record, nonce) {
		return nil, errWrongStartCode
	}
	return q.leaseFromOffer(actor, record)
}

// offerWithNonce stores the offer of a chat with the hash of a new start code. The caller holds the lock.
func (q listenerLeases) offerWithNonce(current model.Session, connect bool) (string, error) {
	s := q.store
	adapter, err := listenerAdapter(s, current)
	if err != nil {
		return "", err
	}
	if current.Owner == nil {
		return "", model.NewError(model.CodeUnavailable, "the process of this chat is not known; it cannot start a listener yet")
	}
	next, err := prepareListenerStart(s, current, adapter, connect)
	if err != nil {
		return "", err
	}
	nonce := newID()
	hash := nonceHash(nonce)
	if err := writeListenOffer(s, current, hash); err != nil {
		return "", err
	}
	if next != nil {
		if err := saveListenerCycle(s, current, boundListenerCycle(s, current).issued(current, next, hash)); err != nil {
			return "", errors.Join(err, os.Remove(listenOfferPath(s.dir, current.ID)))
		}
	}
	return nonce, nil
}

// leaseFromOffer binds the internal proof to the registration and owner in the
// offer. Uncoded offers were already taken by the owning client process.
func (q listenerLeases) leaseFromOffer(actor string, record listenOffer) (*Lease, error) {
	s := q.store
	proof, release := calls(s).listenerGrant(record.callRecord)
	var current model.Session
	var start codedListenerStart
	err := s.readLocked(func() error {
		var err error
		current, err = authorizeListenOffer(s, actor, proof, record)
		if err == nil && record.SecretHash != "" {
			start, err = prepareCodedStart(s, current, record)
		}
		return err
	})
	if err != nil {
		release()
		return nil, err
	}
	if record.SecretHash == "" {
		lease, err := takeListenerLock(s, current, actor, proof, release)
		if err != nil {
			release()
		}
		return lease, err
	}
	lease, err := start.lock(s, current, proof, release)
	if err != nil {
		release()
		return nil, err
	}
	if err := start.redeem(lease); err != nil {
		lease.Close(err)
		return nil, err
	}
	return lease, nil
}
