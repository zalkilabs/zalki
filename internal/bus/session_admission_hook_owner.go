package bus

import "github.com/zalkilabs/zalki/internal/model"

func refreshAdmissionHookOwner(s Store, current *model.Session, refresh bool, fresh *admissionFreshGuard) (bool, error) {
	if current.Owner != nil && !refresh {
		return false, nil
	}
	owner, conflict, err := observeGuardedAdmissionOwner(s, *current, admissionHookOwner, fresh)
	if err != nil {
		return false, err
	}
	if owner == nil {
		return false, nil
	}
	if sameAdmissionOwner(owner, current.Owner) {
		return false, nil
	}
	if conflict {
		// Keep the first observation's wide guard while attachment re-reads the
		// native source. A different second result cannot erase this obligation.
		current.Owner = owner
		return true, nil
	}
	return false, nil
}
