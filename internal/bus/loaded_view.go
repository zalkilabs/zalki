package bus

import (
	"context"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// loadedAskTotal is the time limit of all questions about loaded chats in one
// listing together.
const loadedAskTotal = 1500 * time.Millisecond

// ShowLoadedChats changes only what is shown. A row of a chat that its client
// says, for sure, is not loaded right now shows idle_wake false: it cannot wake
// while idle. A row the client says nothing about, or says is loaded, stays as
// it is: a missing idle_wake promises nothing. Nothing is stored, and no row is
// added, left out or reordered. What is shown can be out of date as soon as it is
// shown: it describes the moment of the question.
func (s *Service) ShowLoadedChats(ctx context.Context, rows []AgentInfo) []AgentInfo {
	want := map[string]string{}
	for _, row := range rows {
		if !row.Self && row.IdleWake == nil {
			want[row.ID] = row.generation
		}
	}
	notLoaded := notLoadedChats(ctx, s.Store, want)
	if len(notLoaded) == 0 {
		return rows
	}
	shown := make([]AgentInfo, len(rows))
	for i, row := range rows {
		if notLoaded[row.ID] {
			cannot := false
			row.IdleWake = &cannot
		}
		shown[i] = row
	}
	return shown
}

// NotLoadedChats returns the IDs, among the given listed sessions, whose client
// says that the chat is not loaded right now. The listed sessions have lost the
// private fields that the question needs, so each one is found again, by ID and
// generation, in the stored records.
func (s *Service) NotLoadedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	want := make(map[string]string, len(sessions))
	for _, v := range sessions {
		want[v.ID] = v.Generation
	}
	return notLoadedChats(ctx, s.Store, want)
}

// notLoadedChats asks the clients about the wanted chats: ID and the generation
// that the listing showed. A chat is left out when its client cannot say, is
// slow, or has a problem: nothing is guessed. The questions read and change
// nothing. The time limit loadedAskTotal bounds only the questions to the
// clients; the one read of the stored records before them waits for the journal
// lock like any other read.
func notLoadedChats(ctx context.Context, s Store, want map[string]string) map[string]bool {
	byKind := loadableByKind(s, storedAsListed(ctx, s, want))
	if len(byKind) == 0 {
		return nil
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, loadedAskTotal)
	defer cancel()
	notLoaded := map[string]bool{}
	for kind, group := range byKind {
		for id, loaded := range askLoaded(ctx, caller, s, kind, group) {
			if !loaded {
				notLoaded[id] = true
			}
		}
	}
	return notLoaded
}

// storedAsListed returns the stored live sessions of the wanted IDs, only when a
// session still has the generation that the listing showed. A chat that
// registered again, and so may talk to another profile, is left out. With
// nothing wanted, or a caller that is gone, the journal is not even opened.
func storedAsListed(ctx context.Context, s Store, want map[string]string) []model.Session {
	if len(want) == 0 || ended(ctx) {
		return nil
	}
	var found []model.Session
	_ = s.readLocked(func() error {
		sessions, err := s.rawSessions()
		if err != nil {
			return err
		}
		for _, v := range sessions {
			if generation, ok := want[v.ID]; ok && !v.Retired && generation == v.Generation {
				found = append(found, v)
			}
		}
		return nil
	})
	return found
}

// loadableByKind groups the live sessions whose client can say whether a chat
// is loaded by client kind.
func loadableByKind(s Store, sessions []model.Session) map[string][]model.Session {
	found := map[string][]model.Session{}
	for _, v := range sessions {
		if !v.Retired && canSayLoaded(s, v) {
			found[v.Kind] = append(found[v.Kind], v)
		}
	}
	return found
}

// canSayLoaded tells whether the client of the session answers the question.
func canSayLoaded(s Store, v model.Session) bool {
	adapter, err := s.registry.Lookup(v.Kind)
	if err != nil {
		return false
	}
	_, ok := adapter.(agent.LoadedAdapter)
	return ok
}

// askLoaded asks one client about its sessions. A client that panics gives no
// answer. Answers are not used once the caller is gone. When only the time limit
// ended, the answers that the client did give in time are kept.
func askLoaded(ctx, caller context.Context, s Store, kind string, sessions []model.Session) map[string]bool {
	defer recoverQuestion(s, kind)
	adapter, err := s.registry.Lookup(kind)
	if err != nil {
		return nil
	}
	asker, ok := adapter.(agent.LoadedAdapter)
	if !ok {
		return nil
	}
	answers := asker.LoadedChats(ctx, sessions)
	if ended(caller) {
		return nil
	}
	return answers
}
