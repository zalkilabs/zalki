package bus

import (
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// AgentInfo is the discovery view. Journal schemas, native IDs, adapter state,
// credential hashes and endpoint details are not part of the MCP contract.
type AgentInfo struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Self bool   `json:"self,omitempty"`
	// Task is the agent's own unverified claim. Empty claims are omitted.
	Task      string             `json:"task,omitempty"`
	CWD       string             `json:"cwd"`
	State     model.SessionState `json:"state,omitempty"`
	Liveness  model.Liveness     `json:"liveness,omitempty"`
	UpdatedAt string             `json:"updated_at"`
	// IdleFor is the time since the last observed activity, as plain words. It is
	// set only for the MCP view, and only when the time is long enough to matter.
	IdleFor  string `json:"idle_for,omitempty"`
	IdleWake *bool  `json:"idle_wake,omitempty"`
	// ApprovalSince is when the oldest message held for this session's permission
	// prompt started to wait. It is set only while a message is held.
	ApprovalSince string `json:"approval_since,omitempty"`
	// ApprovalHeld is how many messages wait for that prompt. It is set with ApprovalSince.
	ApprovalHeld int  `json:"-"`
	Unavailable  bool `json:"unavailable,omitempty"`
	// LastTurn is "failed" when the client says that the newest turn ended with an
	// error after the last activity. The row then shows ready. It is set only by
	// ShowFailedTurns, never by discovery.
	LastTurn string `json:"last_turn,omitempty"`
	// generation is the generation of the stored session that this row was built
	// from. It is never shown. A later question about the chat is asked only when
	// the stored session still has this generation: a chat that registers again
	// gets a new one, and may talk to another client profile.
	generation string
}

func (s Store) Discover() ([]AgentInfo, error) {
	return s.DiscoverFor("", "")
}

// DiscoverFor optionally marks the authenticated caller. Partial or invalid
// credentials fail the entire call rather than silently losing self identity.
func (s Store) DiscoverFor(actor, key string) ([]AgentInfo, error) {
	info, _, err := s.DiscoverWithWarnings(actor, key)
	return info, err
}

func (s Store) DiscoverWithWarnings(actor, key string) ([]AgentInfo, int, error) {
	rows, _, skipped, err := discoverRows(s, actor, key)
	return rows, skipped, err
}

// discoverRows is DiscoverWithWarnings. It also returns the stored sessions the
// rows were built from, one for each row in the same order, all from one locked read.
func discoverRows(s Store, actor, key string) ([]AgentInfo, []model.Session, int, error) {
	if (actor == "") != (key == "") {
		return nil, nil, 0, model.NewError(model.CodeInvalidInput, "actor and capability must be provided together")
	}
	var sessions []model.Session
	var skipped int
	approvalSince := map[string]string{}
	unavailable := map[string]bool{}
	err := s.readLocked(func() error {
		if actor != "" {
			if _, err := s.authenticate(actor, key); err != nil {
				return err
			}
		}
		var err error
		sessions, skipped, err = s.sessionsWithWarnings()
		if err != nil {
			return err
		}
		collectHoldStarts(s, sessions, approvalSince)
		unavailable = admissionUnavailableView(s, sessions)
		return nil
	})
	if err != nil {
		return nil, nil, 0, err
	}
	info := make([]AgentInfo, 0, len(sessions))
	for _, v := range sessions {
		v = withScreenView(s, v)
		row := AgentInfo{ID: v.ID, Name: v.Name, Self: v.ID == actor, Task: v.Task, CWD: v.CWD, State: v.State,
			Liveness: v.Liveness, UpdatedAt: v.UpdatedAt, Unavailable: unavailable[v.ID], generation: v.Generation}
		row = withApprovalView(row, v, approvalSince[v.ID])
		if row.State == model.StateReady {
			row.State = ""
		}
		if row.Liveness == "unknown" {
			row.Liveness = ""
		}
		if updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt); err == nil {
			row.UpdatedAt = updated.UTC().Format(time.RFC3339)
		}
		if !v.Receive.IdleWake {
			idleWake := false
			row.IdleWake = &idleWake
		}
		info = append(info, row)
	}
	return info, sessions, skipped, nil
}

// oldestHold is a plain function, so the Store gains no method. It is the time the oldest message held for target's permission prompt
// started to wait, or "" when no readable held message has one. The caller holds
// the journal lock. It reads, and changes nothing.
func oldestHold(s Store, target string) string {
	queued, _, err := approvals(s).queuedApprovals(target)
	if err != nil {
		return ""
	}
	oldest, oldestAt := "", time.Time{}
	for _, msg := range queued {
		if msg.Receipt == nil {
			continue
		}
		// Compare the instants, not the text: ".1Z" is earlier than ".11Z".
		if at, err := time.Parse(time.RFC3339Nano, msg.Receipt.At); err == nil && (oldest == "" || at.Before(oldestAt)) {
			oldest, oldestAt = msg.Receipt.At, at
		}
	}
	return oldest
}

// collectHoldStarts fills since with the oldest hold start of each session that
// has held messages. Only such a session causes a message scan.
func collectHoldStarts(s Store, sessions []model.Session, since map[string]string) {
	for _, v := range sessions {
		if v.ApprovalHeld > 0 {
			since[v.ID] = oldestHold(s, v.ID)
		}
	}
}

// withApprovalView shows a session with a held message as waiting for a
// permission prompt, also for a client whose hook does not say so. It changes
// the view only: no stored state changes.
func withApprovalView(row AgentInfo, v model.Session, since string) AgentInfo {
	if since != "" && !v.Retired {
		row.State, row.ApprovalSince, row.ApprovalHeld = model.StateApproval, since, v.ApprovalHeld
	}
	return row
}

// withScreenView says that a session cannot be woken now when its client keeps
// several chats in one process and this one is not the chat on screen: a message
// to it waits for its next model call. The caller holds no lock.
func withScreenView(s Store, v model.Session) model.Session {
	if !v.Receive.IdleWake {
		return v
	}
	adapter, err := s.registry.Lookup(v.Kind)
	if err != nil || !adapter.Descriptor().Lifecycle.TracksActiveChat || s.IsActiveChat(v.ID) {
		return v
	}
	v.Receive.IdleWake = false
	return v
}
