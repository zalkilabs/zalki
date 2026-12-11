package bus

import (
	"errors"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

func observedAdmissionOwnerConflict(err error) bool {
	var observation agent.SessionOwnerObservationError
	return errors.As(err, &observation) && observation.ObservedOwnerConflict()
}

// Native observations and the saved core owner have different authority. The
// tagged existing proposal binds their conflict without replacing the core
// comparison or creating a reverse topology move on every later ordinary call.
func nativeAdmissionConflictProposal(core, observed *model.ProcessRef) string {
	return admissionDigest([]byte("native-owner-conflict/v1:" + admissionOwnerIdentity(core) + ":" + admissionOwnerIdentity(observed)))
}
func nativeAdmissionConflictOperation(op *admissionOperation) bool {
	return op != nil && op.Kind == "uncertainty" && op.Proposal == nativeAdmissionConflictProposal(op.PriorOwner, op.NextOwner)
}
