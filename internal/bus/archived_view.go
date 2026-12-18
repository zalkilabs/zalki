package bus

import (
	"context"
	"errors"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// archivedState is what a row shows for a chat that its client says, with
// proof, was archived. It is only shown: nothing stored has this state.
const archivedState model.SessionState = "archived"

// archivedQuestion asks whether a chat was archived in its client.
func archivedQuestion(adapter agent.Adapter) func(context.Context, []model.Session) map[string]bool {
	if asker, ok := adapter.(agent.ArchivedAdapter); ok {
		return asker.ArchivedChats
	}
	return nil
}

// shownArchivedQuestion is the question for the places that change what a row
// shows. A stored session that holds approvals or waits at an approval is not
// asked about, even when its row does not show it: such a chat keeps its state.
// The refusal of an ambiguous name only describes the chats, so it asks about all
// of them.
func shownArchivedQuestion(adapter agent.Adapter) func(context.Context, []model.Session) map[string]bool {
	ask := archivedQuestion(adapter)
	if ask == nil {
		return nil
	}
	return func(ctx context.Context, sessions []model.Session) map[string]bool {
		free := make([]model.Session, 0, len(sessions))
		for _, v := range sessions {
			if v.ApprovalHeld == 0 && v.State != model.StateApproval {
				free = append(free, v)
			}
		}
		if len(free) == 0 {
			return nil
		}
		return ask(ctx, free)
	}
}

// ShowArchivedChats changes only what is shown. A row of a chat that its client
// proves is archived shows the state "archived", when it is ready or busy and
// holds no approval. A row that awaits or holds an approval keeps its state and
// its approval fields. Nothing else changes: not idle_wake, the last turn, the
// times, the order, the ID or the rows that are left out. Nothing is stored. What
// is shown describes the moment of the last answer and can be out of date as soon
// as it is shown.
func (s *Service) ShowArchivedChats(ctx context.Context, rows []AgentInfo) []AgentInfo {
	want := map[string]string{}
	for _, row := range rows {
		if !row.Self && canShowArchived(row) {
			want[row.ID] = row.generation
		}
	}
	archived := askChats(ctx, s.Store, want, shownArchivedQuestion)
	if len(archived) == 0 {
		return rows
	}
	shown := make([]AgentInfo, len(rows))
	for i, row := range rows {
		if archived[row.ID] && canShowArchived(row) {
			row.State = archivedState
		}
		shown[i] = row
	}
	return shown
}

// canShowArchived tells whether the state of a row may be replaced: it is ready
// or busy and holds no approval.
func canShowArchived(row AgentInfo) bool {
	return (row.State == "" || row.State == model.StateReady || row.State == model.StateBusy) &&
		row.ApprovalSince == "" && row.ApprovalHeld == 0
}

// ArchivedChats returns the IDs, among the given listed sessions, whose client
// proves that the chat was archived. The listed sessions have lost the private
// fields that the question needs, so each one is found again, by ID and
// generation, in the stored records.
func (s *Service) ArchivedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	want := make(map[string]string, len(sessions))
	for _, v := range sessions {
		want[v.ID] = v.Generation
	}
	return askChats(ctx, s.Store, want, shownArchivedQuestion)
}

// markArchivedInRefusal gives the refusal of an ambiguous name the information
// that the client of a listed chat proves it was archived. It runs after the
// reservation has ended and its lock is released, only for that refusal. It never
// resolves the name again and never submits again. Without proof the refusal is
// returned unchanged. The time limit bounds only the questions to the clients;
// the stored read before them waits for the journal lock like any other read.
func markArchivedInRefusal(ctx context.Context, s Store, err error) error {
	var ambiguous *ambiguousNameError
	if !errors.As(err, &ambiguous) {
		return err
	}
	want := make(map[string]string, len(ambiguous.listed))
	for _, v := range ambiguous.listed {
		want[v.ID] = v.Generation
	}
	archived := askChats(ctx, s, want, archivedQuestion)
	if len(archived) == 0 {
		return err
	}
	return ambiguous.refusal(time.Now(), archived)
}
