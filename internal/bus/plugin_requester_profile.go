package bus

import (
	"github.com/zalkilabs/zalki/internal/model"
)

// PluginRequesterProfile is a registered requester observation, not proof of
// the running client's process ownership or effective live permissions.
type PluginRequesterProfile struct {
	ID              string            `json:"id"`
	Generation      string            `json:"generation"`
	CWD             string            `json:"cwd"`
	NativeConfigDir string            `json:"native_config_dir"`
	Owner           *model.ProcessRef `json:"owner"`
	Liveness        model.Liveness    `json:"liveness"`
}

// RequesterProfile reads one exact registration in this live journal view. A chat
// that was replaced has no profile.
// The caller must first authorize its bound plugin and own inbox reservation.
// Discovery never uses this operation. No native activity is recorded.
func (v JournalView) RequesterProfile(id, generation, plugin string) (PluginRequesterProfile, error) {
	unavailable := model.NewError(model.CodeUnavailable, "requester profile is unavailable")
	if model.ValidateSessionAddress(id) != nil || model.IsPluginInboxAddress(id) || !model.IsCanonicalUUID(generation) || !validSessionPluginName(plugin) {
		return PluginRequesterProfile{}, unavailable
	}
	store, cache, done, err := v.acquirePluginMembers()
	if err != nil {
		return PluginRequesterProfile{}, err
	}
	defer done()
	entry := cache.native(store, id)
	row := entry.record
	if entry.err != nil {
		return PluginRequesterProfile{}, unavailable
	}
	if row.Retired || !entry.live || !sessionPolicyAllowsPlugin(entry.policy, entry.policyValid, plugin) || !validRequesterProfile(row) {
		return PluginRequesterProfile{}, unavailable
	}
	// A chat with a replacement record has no profile, also before it is retired.
	// A record that cannot be read gives no profile either.
	if _, replaced, err := replacementOf(store, id); err != nil || replaced {
		return PluginRequesterProfile{}, unavailable
	}
	live := store.sessionLiveness(row)
	if live == model.LivenessExited {
		return PluginRequesterProfile{}, unavailable
	}
	if row.Generation != generation {
		return PluginRequesterProfile{}, model.NewError(model.CodeConflict, "requester generation changed")
	}
	owner := model.ProcessRef{PID: row.Owner.PID, Start: row.Owner.Start, Role: row.Owner.Role}
	return PluginRequesterProfile{ID: row.ID, Generation: row.Generation, CWD: row.CWD, NativeConfigDir: row.NativeConfigDir, Owner: &owner, Liveness: live}, nil
}

func validRequesterProfile(row model.Session) bool {
	return validNativeConfigRoot(row.NativeConfigDir) && validNativeConfigRoot(row.CWD) && row.Owner != nil && row.Owner.PID > 1 && row.Owner.Start != "" && row.Owner.Role != ""
}
