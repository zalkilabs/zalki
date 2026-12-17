package bus

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

const (
	// turnAskAfter is how long a busy session must have shown no activity before
	// its client is asked about the newest turn.
	turnAskAfter = 2 * time.Minute
	// turnAskTotal is the time limit of all questions of one listing together.
	turnAskTotal = 1500 * time.Millisecond
	// turnAskParallel is how many clients are asked at the same time.
	turnAskParallel = 4
	// turnAskAgain is how long this process remembers an answer, and does not ask again.
	turnAskAgain = 30 * time.Second
	// lastTurnFailed is the value of AgentInfo.LastTurn.
	lastTurnFailed = "failed"
)

// silentTurns remembers, per process, the sessions that gave no clear answer
// to the question, and when. A yes is never remembered: a turn may have started
// without a hook, so every listing asks again.
var silentTurns = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// turnKey names what was asked: the session, its registration and its exact last activity.
func turnKey(v model.Session) string { return v.ID + "|" + v.Generation + "|" + v.UpdatedAt }

// askedSilently tells whether the session gave no clear answer less than
// turnAskAgain ago, for the same registration and exact last activity. It
// forgets older entries.
func askedSilently(key string, now time.Time) bool {
	silentTurns.Lock()
	defer silentTurns.Unlock()
	for other, at := range silentTurns.at {
		if now.Sub(at) >= turnAskAgain {
			delete(silentTurns.at, other)
		}
	}
	_, ok := silentTurns.at[key]
	return ok
}

func rememberSilence(key string, now time.Time) {
	silentTurns.Lock()
	defer silentTurns.Unlock()
	silentTurns.at[key] = now
}

// staleBusyRows maps the ID of each row that shows busy with no activity for
// turnAskAfter to its last activity as the row shows it. A session that waits
// for a prompt shows approval and is not among them.
func staleBusyRows(rows []AgentInfo, now time.Time) map[string]string {
	found := map[string]string{}
	for _, row := range rows {
		if updated, err := time.Parse(time.RFC3339Nano, row.UpdatedAt); err == nil && row.State == model.StateBusy && now.Sub(updated) >= turnAskAfter {
			found[row.ID] = row.UpdatedAt
		}
	}
	return found
}

// storedBusy returns the stored sessions of the given rows that are still busy
// with the last activity the row shows.
func storedBusy(s Store, rows map[string]string) []model.Session {
	var found []model.Session
	_ = s.readLocked(func() error {
		sessions, err := s.rawSessions()
		if err != nil {
			return err
		}
		for _, v := range sessions {
			if shown, ok := rows[v.ID]; ok && !v.Retired && v.State == model.StateBusy && rowTime(v.UpdatedAt) == shown {
				found = append(found, v)
			}
		}
		return nil
	})
	return found
}

// rowTime writes a stored time as discovery shows it.
func rowTime(stored string) string {
	if updated, err := time.Parse(time.RFC3339Nano, stored); err == nil {
		return updated.UTC().Format(time.RFC3339)
	}
	return stored
}

// canSayFailedTurn tells whether the client of the session answers the question.
func canSayFailedTurn(s Store, v model.Session) bool {
	adapter, err := s.registry.Lookup(v.Kind)
	if err != nil {
		return false
	}
	_, ok := adapter.(agent.TurnFailedAdapter)
	return ok
}

// failedTurn is a session whose client said that its newest turn failed, and when.
type failedTurn struct {
	session model.Session
	at      time.Time
}

// failedAfterActivity tells whether a failure at the given time came after the
// last activity Zalki stored for the session. The same second counts: a failure
// and the hook that came just before it often share one, and a newer turn would
// have cleared the error status.
func failedAfterActivity(v model.Session, at time.Time) bool {
	active, err := time.Parse(time.RFC3339Nano, v.UpdatedAt)
	return err == nil && at.Unix() >= active.Unix()
}

// askFailedTurns asks the clients of the sessions, turnAskParallel at a time and
// all within turnAskTotal, or sooner if caller ends. It starts no question after
// the time is over, and a session that was not asked, or whose question was cut
// off by caller, is not remembered. Without remember nothing is remembered: a
// long-lived server that never lists chats would never clean that memory. It
// returns the sessions whose client said that the newest turn failed after the
// last activity.
func askFailedTurns(caller context.Context, s Store, sessions []model.Session, now time.Time, remember bool) []failedTurn {
	ctx, cancel := context.WithTimeout(caller, turnAskTotal)
	defer cancel()
	return askFailedTurnsWithin(ctx, caller, s, sessions, now, remember)
}

// recoverQuestion makes a client adapter that panics give no answer: it must
// not take a long-lived server down. Use it only with defer.
func recoverQuestion(s Store, id string) {
	if recovered := recover(); recovered != nil {
		s.logEvent(slog.LevelError, "turn.question_panic", eventData{Actor: id, Err: errors.New("client adapter panicked")})
	}
}

// askFailedTurnsWithin is askFailedTurns with the time limit given as ctx, which
// ends with caller or earlier. A session whose question was cut off because
// caller ended is not remembered: the caller, not the client, gave no answer.
func askFailedTurnsWithin(ctx, caller context.Context, s Store, sessions []model.Session, now time.Time, remember bool) []failedTurn {
	asked := make([]bool, len(sessions))
	cut := make([]bool, len(sessions))
	said := make([]bool, len(sessions))
	times := make([]time.Time, len(sessions))
	var wait sync.WaitGroup
	slots := make(chan struct{}, turnAskParallel)
	for i, v := range sessions {
		if !takeSlot(ctx, slots) {
			break
		}
		asked[i] = true
		wait.Add(1)
		go func() {
			defer func() { <-slots; wait.Done() }()
			defer recoverQuestion(s, v.ID)
			if adapter, err := s.registry.Lookup(v.Kind); err == nil {
				if asker, ok := adapter.(agent.TurnFailedAdapter); ok {
					at, ok := asker.LastFailedTurn(ctx, v)
					// An answer that came after the time limit is not used.
					said[i], times[i] = ok && ctx.Err() == nil && failedAfterActivity(v, at), at
					cut[i] = ended(caller)
				}
			}
		}()
	}
	wait.Wait()
	var failed []failedTurn
	for i, v := range sessions {
		if remember && asked[i] && !said[i] && !cut[i] {
			rememberSilence(turnKey(v), now)
		}
		if said[i] {
			failed = append(failed, failedTurn{session: v, at: times[i]})
		}
	}
	return failed
}

// takeSlot waits for a free slot and tells whether a question may start. It
// does not when the time is over. Both can be ready at once, and select then
// picks one at random, so the time is checked again after the slot is taken.
func takeSlot(ctx context.Context, slots chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case slots <- struct{}{}:
	}
	if ended(ctx) {
		<-slots
		return false
	}
	return true
}

// ShowFailedTurns changes only what is shown. A row that shows busy, with no
// activity for two minutes, is shown as ready with LastTurn "failed" when the
// client of the session says that its newest turn ended with an error after the
// last activity. Nothing is stored, no watcher is told, and no message is
// released or delivered. Only rows of the given list can change. After the
// answers the stored session must still be the one that was asked: same
// registration, busy, exactly the same last activity. If a hook came in
// between, the fresh rows are shown. A hook can also be missing or fail, so a
// shown row is a view of the moment, not a promise.
func (s *Service) ShowFailedTurns(actor, key string, rows []AgentInfo) []AgentInfo {
	now := time.Now()
	stale := staleBusyRows(rows, now)
	if len(stale) == 0 {
		return rows
	}
	var unknown []model.Session
	for _, v := range storedBusy(s.Store, stale) {
		if !canSayFailedTurn(s.Store, v) {
			continue
		}
		if !askedSilently(turnKey(v), now) {
			unknown = append(unknown, v)
		}
	}
	failed := askFailedTurns(context.Background(), s.Store, unknown, now, true)
	if len(failed) == 0 {
		return rows
	}
	// The final rows and the exact stored sessions come from one locked read, after
	// the answers. A hold, a hook, a new registration or a removal that came in
	// meanwhile shows in them, and then the row is not changed.
	fresh, sessions, _, err := discoverRows(s.Store, actor, key)
	if err != nil {
		return rows
	}
	asked := make([]model.Session, len(failed))
	for i, f := range failed {
		asked[i] = f.session
	}
	return withFailedTurns(rows, fresh, sessions, asked)
}

// withFailedTurns returns the given rows, each one replaced by its fresh row if it
// has one. A session that said that its newest turn failed is shown as ready after
// a failed turn only if it is in the fresh result, still the registration that was asked,
// still busy with exactly the last activity that was asked, shown as busy, and with no
// held approval in the stored count either (a hold whose record cannot be read yet
// still counts). A chat that is not in the fresh result keeps its row unmarked.
func withFailedTurns(rows, fresh []AgentInfo, sessions, failed []model.Session) []AgentInfo {
	freshAt := map[string]int{}
	for i, row := range fresh {
		freshAt[row.ID] = i
	}
	asked := map[string]model.Session{}
	for _, v := range failed {
		asked[v.ID] = v
	}
	shown := make([]AgentInfo, len(rows))
	for i, row := range rows {
		if at, ok := freshAt[row.ID]; ok {
			row = fresh[at]
			stored, wasAsked := asked[row.ID]
			if wasAsked && row.State == model.StateBusy && !sessions[at].Retired && sessions[at].ApprovalHeld == 0 &&
				sessions[at].Generation == stored.Generation && sessions[at].UpdatedAt == stored.UpdatedAt {
				row.State, row.LastTurn = "", lastTurnFailed
			}
		}
		shown[i] = row
	}
	return shown
}
