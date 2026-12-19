package codex

import (
	"context"
	"maps"
	"sync"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var _ agent.LoadedAdapter = Adapter{}

// maxLoadedProfiles is how many Codex profiles are asked at the same time.
const maxLoadedProfiles = 4

// LoadedChats says, for each given session, whether its thread is loaded in the
// app-server of its Codex profile. One connection is made for each profile, and
// up to maxLoadedProfiles profiles are asked at the same time, so one slow
// profile does not hide the answer of a fast one. The server must name the same
// profile and report a version that supports the question, and the list of
// loaded threads must come in one complete answer. Otherwise the sessions of
// that profile are left out. The questions only read.
//
// When the queue fallback is on, this view is left out.
func (a Adapter) LoadedChats(ctx context.Context, sessions []model.Session) map[string]bool {
	if a.allowQueueFallback {
		return nil
	}
	return askProfiles(ctx, sessions, func(root string, group []model.Session) map[string]bool {
		return loadedInProfile(ctx, root, group, a.clientVersion)
	})
}

// askProfiles groups the sessions by Codex profile and runs ask for each profile,
// up to maxLoadedProfiles at the same time. A failure of one profile never ends
// the listing, and no new profile is started once the time is over. The answers
// that came in time are joined.
func askProfiles(ctx context.Context, sessions []model.Session, ask func(root string, group []model.Session) map[string]bool) map[string]bool {
	byRoot := map[string][]model.Session{}
	for _, v := range sessions {
		if root := codexConfigRoot(v); root != "" {
			byRoot[root] = append(byRoot[root], v)
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxLoadedProfiles)
	answers := map[string]bool{}
	for root, group := range byRoot {
		if !takeSlot(ctx, slots) {
			break // the time is over: no new profile is started
		}
		wg.Go(func() {
			defer func() { <-slots }()
			defer func() { _ = recover() }()
			found := ask(root, group)
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(answers, found)
		})
	}
	wg.Wait()
	return answers
}

// takeSlot waits for a free place among the profiles that are asked. It gives up
// when ctx ends, also when the end and a free place come at the same moment: the
// place is then given back.
func takeSlot(ctx context.Context, slots chan struct{}) bool {
	select {
	case slots <- struct{}{}:
		if ctx.Err() != nil {
			<-slots
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

// loadedInProfile asks one profile about its sessions. It returns nothing when
// the profile gives no certain answer.
func loadedInProfile(ctx context.Context, root string, group []model.Session, clientVersion string) map[string]bool {
	loaded, ok := codexLoadedThreads(ctx, root, clientVersion)
	if !ok || ctx.Err() != nil {
		return nil // an answer that is complete only after the time is over is not used
	}
	answers := map[string]bool{}
	for _, v := range group {
		if threadID, err := model.UUID(v.NativeID); err == nil {
			answers[v.ID] = loaded[threadID]
		}
	}
	return answers
}

// codexLoadedThreads is the set of thread IDs, in lower case, that the
// app-server of the profile has loaded. ok is false when the set is not
// complete and certain.
func codexLoadedThreads(ctx context.Context, root, clientVersion string) (loaded map[string]bool, ok bool) {
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		return nil, false
	}
	client, err := newCodexClient(ctx, endpoint)
	if err != nil {
		return nil, false
	}
	defer client.Close()
	userAgent, err := initializeCodexRead(ctx, client, root, clientVersion)
	if err != nil || !codexVersionAtLeast(userAgent, codexToolOutputVersion) {
		return nil, false
	}
	if err := endpoint.unchanged(); err != nil {
		return nil, false
	}
	return readLoadedThreads(ctx, client)
}

// readLoadedThreads reads the loaded thread IDs in one request without a limit.
// Pages are not used: the server builds each page again, so a thread that
// loaded between two pages could be missing. An answer that points to a next
// page, has no list, or holds an ID that is not a UUID gives no answer.
func readLoadedThreads(ctx context.Context, client *codexClient) (map[string]bool, bool) {
	var page struct {
		Data       []string `json:"data"`
		NextCursor *string  `json:"nextCursor"`
	}
	if err := client.call(ctx, "thread/loaded/list", map[string]any{}, &page); err != nil || page.Data == nil {
		return nil, false
	}
	if page.NextCursor != nil {
		return nil, false // the protocol ends the list with null or no cursor at all
	}
	loaded := make(map[string]bool, len(page.Data))
	for _, id := range page.Data {
		threadID, err := model.UUID(id)
		if err != nil {
			return nil, false
		}
		loaded[threadID] = true
	}
	return loaded, true
}
