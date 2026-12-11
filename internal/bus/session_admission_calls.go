package bus

import (
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
)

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
func (s Store) issueAttestedCall(record callRecord) (grant CallGrant, err error) {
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
