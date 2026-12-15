package bus

import (
	"strings"
	"sync"

	"github.com/zalkilabs/zalki/internal/model"
)

// callGrants holds the proofs of calls that are running now.
type callGrants struct {
	mu     sync.Mutex
	active map[string]activeCallGrant
}

func newCallGrants() *callGrants { return &callGrants{active: map[string]activeCallGrant{}} }

// add remains witnessless: listener leases must not acquire call activity.
func (g *callGrants) add(record callRecord) (string, func()) {
	return g.addGrant(record, nil)
}

// holds reports whether proof is a running call of exactly this session.
func (g *callGrants) holds(proof string, session model.Session) bool {
	if g == nil || !strings.HasPrefix(proof, CallProofPrefix) {
		return false
	}
	g.mu.Lock()
	record, ok := g.active[proof]
	g.mu.Unlock()
	return ok && record.Actor == session.ID && record.Generation == session.Generation
}

// The issue-time witness lives only with its running call. Listener leases use
// add instead; no persisted call/session format or listen-offer API changes.
type activeCallGrant struct {
	callRecord
	activity *admissionActivityWitness
}

func cloneAdmissionWitness(w admissionActivityWitness) admissionActivityWitness {
	w.owner = copyAdmissionOwner(w.owner)
	return w
}

func (g *callGrants) addAttested(record callRecord, witness admissionActivityWitness) (string, func()) {
	return g.addGrant(record, &witness)
}

func (g *callGrants) addGrant(record callRecord, witness *admissionActivityWitness) (string, func()) {
	grant := activeCallGrant{callRecord: record}
	if witness != nil {
		sealed := cloneAdmissionWitness(*witness)
		grant.activity = &sealed
	}
	proof := CallProofPrefix + newID() + newID()
	g.mu.Lock()
	g.active[proof] = grant
	g.mu.Unlock()
	return proof, func() {
		g.mu.Lock()
		delete(g.active, proof)
		g.mu.Unlock()
	}
}

// The external callback retrieves the saved witness; it must never synthesize
// a current snapshot for an old proof. Lookup returns a copy, not mutable state.
func (g *callGrants) attestedWitness(proof string) (admissionActivityWitness, bool) {
	if g == nil || !strings.HasPrefix(proof, CallProofPrefix) {
		return admissionActivityWitness{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	record, ok := g.active[proof]
	if !ok || record.activity == nil || record.Actor != record.activity.subject.Actor || record.Generation != record.activity.subject.Generation {
		return admissionActivityWitness{}, false
	}
	return cloneAdmissionWitness(*record.activity), true
}

// Seal the exact current identity under the journal lock, then the grant-map
// mutex. Release takes only the map mutex, preserving the existing lock order.
func (c callIdentity) issueAttestedCall(record callRecord) (grant CallGrant, err error) {
	s := c.store
	err = s.locked(func() error {
		current, lookupErr := s.session(record.Actor)
		if lookupErr != nil {
			return actorLookupError(record.Actor, lookupErr)
		}
		if current.Generation != record.Generation {
			return model.NewError(model.CodeUnauthorized, "the hook record is from an older registration of this session; call the tool again")
		}
		var proof string
		var release func()
		if current.Kind == "grok" {
			// Grok has a separate current exact-capability activity path. An
			// opaque attested proof is not authority to invent that activity.
			proof, release = s.grants.add(record)
		} else {
			proof, release = s.grants.addAttested(record, captureAdmissionActivity(current, ""))
		}
		grant = CallGrant{Actor: record.Actor, Proof: proof, Release: release}
		return nil
	})
	return grant, err
}

// listenerGrant is witnessless and lasts until the lease releases it.
func (c callIdentity) listenerGrant(record callRecord) (string, func()) {
	return c.store.grants.add(record)
}

func (c callIdentity) attestedWitness(proof string) (admissionActivityWitness, bool) {
	return c.store.grants.attestedWitness(proof)
}
