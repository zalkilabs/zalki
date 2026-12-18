package codex

import (
	"context"
	"maps"
	"slices"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var _ agent.ArchivedAdapter = Adapter{}

const (
	// codexArchivedListVersion is the oldest Codex version whose thread list is
	// known to filter by archived state and by thread ID together.
	codexArchivedListVersion = "0.178.0"
	// archivedBatchSize is the most thread IDs in one thread list request.
	archivedBatchSize = 100
)

// ArchivedChats says which of the given sessions are archived in Codex. It
// connects once to the app-server of each profile (up to maxLoadedProfiles
// profiles at the same time). For each batch of at most archivedBatchSize
// threads it asks for the active threads first and the archived threads last,
// both with the same IDs. A chat is archived only when the last answer lists it
// and the first one does not. The two answers are not one snapshot, so the result
// describes the moment of the last answer. A problem with one batch leaves out
// that batch; the wrong profile or a version that was not checked leaves out the
// whole profile. The questions only read.
func (a Adapter) ArchivedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	return askProfiles(ctx, sessions, func(root string, group []model.Session) map[string]bool {
		return archivedInProfile(ctx, root, group, a.clientVersion)
	})
}

// archivedInProfile asks one profile about the threads of its sessions.
func archivedInProfile(ctx context.Context, root string, group []model.Session, clientVersion string) map[string]bool {
	sessionsOf := map[string][]string{} // thread ID in lower case -> session IDs
	for _, v := range group {
		if threadID, err := model.UUID(v.NativeID); err == nil {
			sessionsOf[threadID] = append(sessionsOf[threadID], v.ID)
		}
	}
	if len(sessionsOf) == 0 {
		return nil
	}
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		return nil
	}
	client, err := newCodexClient(ctx, endpoint)
	if err != nil {
		return nil
	}
	defer client.Close()
	userAgent, err := initializeCodexRead(ctx, client, root, clientVersion)
	if err != nil || !codexVersionAtLeast(userAgent, codexArchivedListVersion) || endpoint.unchanged() != nil {
		return nil
	}
	answers := map[string]bool{}
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(sessionsOf)), archivedBatchSize) {
		if ctx.Err() != nil {
			break
		}
		archived, ok := archivedInBatch(ctx, client, batch)
		if !ok || ctx.Err() != nil {
			continue // an answer that is complete only after the time is over is not used
		}
		for _, threadID := range archived {
			for _, id := range sessionsOf[threadID] {
				answers[id] = true
			}
		}
	}
	return answers
}

// archivedInBatch returns the threads of the batch that the archived list names
// and the active list does not. ok is false when either answer is not complete
// and certain.
func archivedInBatch(ctx context.Context, client *codexClient, batch []string) (archived []string, ok bool) {
	active, ok := listedThreads(ctx, client, false, batch)
	if !ok {
		return nil, false
	}
	last, ok := listedThreads(ctx, client, true, batch)
	if !ok {
		return nil, false
	}
	for _, id := range batch {
		if last[id] && !active[id] {
			archived = append(archived, id)
		}
	}
	return archived, true
}

// listedThreads asks for the threads of the batch with one archived state, in
// one request with a limit that holds the whole batch. Only the IDs of the
// answer are read. An answer that points to a next page, has no list, or names a
// thread that was not asked for, twice, or with an ID that is not a UUID gives no
// answer. The request has no empty ID list and no ID that is not a UUID: the
// batch holds only checked IDs.
func listedThreads(ctx context.Context, client *codexClient, archived bool, batch []string) (map[string]bool, bool) {
	var page struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
		NextCursor *string `json:"nextCursor"`
	}
	params := map[string]any{
		"archived":          archived,
		"includedThreadIds": batch,
		"modelProviders":    []string{}, // all providers, not only the current one
		"limit":             len(batch),
	}
	if err := client.call(ctx, "thread/list", params, &page); err != nil || page.Data == nil || page.NextCursor != nil {
		return nil, false
	}
	asked := make(map[string]bool, len(batch))
	for _, id := range batch {
		asked[id] = true
	}
	listed := make(map[string]bool, len(page.Data))
	for _, row := range page.Data {
		id, err := model.UUID(row.ID)
		if err != nil || !asked[id] || listed[id] {
			return nil, false
		}
		listed[id] = true
	}
	return listed, true
}
