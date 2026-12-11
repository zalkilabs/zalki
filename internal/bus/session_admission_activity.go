package bus

import (
	"strings"

	"github.com/zalkilabs/zalki/internal/model"
)

// ObserveActivity is called ONCE by an authenticated external MCP/CLI entry.
// Internal name/receipt/discovery formatting never invokes it. Failure to record
// activity cannot replace an already accepted message's recorded outcome.
func (s *Service) ObserveActivity(actor, key string, attempts ...ActivityAttempt) error {
	return s.Store.observeAdmissionActivity(actor, key, attempts...)
}

func (s Store) observeAdmissionActivity(actor, key string, attempts ...ActivityAttempt) error {
	if strings.HasPrefix(key, CallProofPrefix) {
		// Retrieve the sealed issue-time value, never a fresh snapshot for an
		// old proof. Current attested clients have no Grok admission state.
		w, ok := s.grants.attestedWitness(key)
		if !ok || w.subject.Actor != actor || w.subject.Kind == "grok" {
			return admissionFailure("evidence_unavailable", nil)
		}
		return nil
	}
	if !strings.HasPrefix(actor, "grok:") {
		return nil // No admission IO for anonymous or non-Grok external activity.
	}
	return s.locked(func() error {
		current, err := s.authenticate(actor, key)
		if err != nil {
			return err
		}
		present, err := admissionAttemptAlreadyPresent(s, current, key, attempts)
		if err != nil || present {
			return err
		}
		return observeAdmissionActivityLocked(s, current)
	})
}

func observeAdmissionActivityLocked(s Store, current model.Session) error {
	fresh := admissionFreshGuard{}
	owner, conflict, nativeErr := observeGuardedAdmissionOwner(s, current, admissionExternalOwner, &fresh)
	if nativeErr != nil {
		return admissionFailure("evidence_unavailable", nativeErr)
	}
	if conflict {
		// A scan failure cannot erase the guard already written for this observation.
		_, err := reconcileAdmissionLocked(s, fresh)
		if err != nil {
			return admissionFailure("observed_native_conflict", err)
		}
		return admissionFailure("observed_native_conflict", nativeErr)
	}
	if owner == nil {
		return admissionFailure("evidence_unavailable", nativeErr)
	}
	v, err := reconcileAdmissionLocked(s)
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}

	r, err := v.files.read(admissionSubjectOf(current))
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	return clearAdmissionLocked(v.files, captureAdmissionActivity(current, r.Barrier), current, v.head, admissionBuild())
}

func checkDestinationAdmission(s Store, target model.Session) error {
	if target.Kind != "grok" {
		return nil
	}
	v, err := reconcileAdmissionLocked(s)
	if err != nil {
		return admissionFailure("evidence_unavailable", err)
	}
	return checkAdmissionLocked(v.files, target, admissionBuild(), currentAdmissionEvidence{verified: true})
}
