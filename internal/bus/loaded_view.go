package bus

import (
	"context"
	"maps"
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
// nothing. The time limit loadedAskTotal bounds the questions to the clients
// (see askChats).
func notLoadedChats(ctx context.Context, s Store, want map[string]string) map[string]bool {
	notLoaded := map[string]bool{}
	for id, loaded := range askChats(ctx, s, want, loadedQuestion) {
		if !loaded {
			notLoaded[id] = true
		}
	}
	return notLoaded
}

// chatQuestion is one read-only question that a client may be able to answer
// about its chats. It returns the way to ask the adapter, or nil when the adapter
// cannot answer. The answers only name the chats that the client is sure about.
type chatQuestion func(agent.Adapter) func(context.Context, []model.Session) map[string]bool

// loadedQuestion asks whether a chat is loaded in the background service.
func loadedQuestion(adapter agent.Adapter) func(context.Context, []model.Session) map[string]bool {
	if asker, ok := adapter.(agent.LoadedAdapter); ok {
		return asker.LoadedChats
	}
	return nil
}

// askChats asks the clients one question about the wanted chats: ID and the
// generation that the listing showed. A chat is left out of the answers when its
// client cannot say, is slow, or has a problem: nothing is guessed. The time limit
// loadedAskTotal bounds only the questions to the clients (and ends earlier with
// the limit of the caller, and with the shared limit of a listing, which also
// counts the wait of the read of the stored records before them for the journal
// lock).
func askChats(ctx context.Context, s Store, want map[string]string, question chatQuestion) map[string]bool {
	if questionLimit(ctx) <= 0 {
		return nil
	}
	byKind := loadableByKind(s, storedAsListed(ctx, s, want), question)
	// The read can wait for the journal lock, so the time that is left is worked
	// out again after it: a shared limit that ended during the wait ends the question.
	limit := questionLimit(ctx)
	if len(byKind) == 0 || limit <= 0 {
		return nil
	}
	caller := ctx
	ctx, cancel := context.WithTimeout(caller, limit)
	defer cancel()
	answers := map[string]bool{}
	for kind, group := range byKind {
		maps.Copy(answers, askKind(ctx, caller, s, kind, group, question))
	}
	return answers
}

// questionBudget is the context key of the time limit that all the questions of
// one listing share.
type questionBudget struct{}

// WithQuestionBudget gives the caller one time limit for all the questions that
// it asks about the chats of one listing, so that two kinds of question together
// never take longer than one. The context is not cancelled when the limit is
// reached: the caller is still there, and the answers that came in time are used.
func WithQuestionBudget(ctx context.Context) context.Context {
	return context.WithValue(ctx, questionBudget{}, time.Now().Add(loadedAskTotal))
}

// questionLimit is the time that one question has: the time that is left of the
// shared limit of its listing, or the whole limit when it has no listing.
func questionLimit(ctx context.Context) time.Duration {
	if end, ok := ctx.Value(questionBudget{}).(time.Time); ok {
		return time.Until(end)
	}
	return loadedAskTotal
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

// loadableByKind groups the live sessions whose client can answer the question
// by client kind.
func loadableByKind(s Store, sessions []model.Session, question chatQuestion) map[string][]model.Session {
	found := map[string][]model.Session{}
	for _, v := range sessions {
		if !v.Retired && canAnswer(s, v.Kind, question) {
			found[v.Kind] = append(found[v.Kind], v)
		}
	}
	return found
}

// canAnswer tells whether the client of the kind answers the question.
func canAnswer(s Store, kind string, question chatQuestion) bool {
	adapter, err := s.registry.Lookup(kind)
	return err == nil && question(adapter) != nil
}

// askKind asks one client about its sessions. A client that panics gives no
// answer. Answers are not used once the caller is gone. When only the time limit
// ended, the answers that the client did give in time are kept.
func askKind(ctx, caller context.Context, s Store, kind string, sessions []model.Session, question chatQuestion) map[string]bool {
	defer recoverQuestion(s, kind)
	adapter, err := s.registry.Lookup(kind)
	if err != nil {
		return nil
	}
	ask := question(adapter)
	if ask == nil {
		return nil
	}
	answers := ask(ctx, sessions)
	if ended(caller) {
		return nil
	}
	return answers
}
