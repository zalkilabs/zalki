package codex

import (
	"context"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var _ agent.TurnFailedAdapter = Adapter{}

// LastFailedTurn returns when the newest turn of the thread ended with an
// error. The app-server must say systemError for the thread, and its newest
// turn must be failed, with a completion time (whole Unix seconds) that is not
// in the future. Idle, completed and interrupted do not count: idle says nothing
// about the same chat in another Codex process, and the turn list can call a
// running turn interrupted. The questions only read.
func (a Adapter) LastFailedTurn(ctx context.Context, v model.Session) (time.Time, bool) {
	threadID, err := model.UUID(v.NativeID)
	root := codexConfigRoot(v)
	if err != nil || root == "" {
		return time.Time{}, false
	}
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		return time.Time{}, false
	}
	client, err := newCodexClient(ctx, endpoint)
	if err != nil {
		return time.Time{}, false
	}
	defer client.Close()
	if _, err := initializeCodexRead(ctx, client, root, a.clientVersion); err != nil {
		return time.Time{}, false
	}
	if codexThreadStatus(ctx, client, threadID) != "systemError" {
		return time.Time{}, false
	}
	return codexNewestFailedTurn(ctx, client, threadID)
}

// initializeCodexRead opens a read-only exchange. It names the client, and it
// refuses an app-server that belongs to another Codex profile. It returns the
// user agent the server reported.
func initializeCodexRead(ctx context.Context, client *codexClient, root, clientVersion string) (string, error) {
	var initialized struct {
		CodexHome string `json:"codexHome"`
		UserAgent string `json:"userAgent"`
	}
	if err := client.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "zalki", "version": clientVersion},
	}, &initialized); err != nil {
		return "", err
	}
	if !codexPathsMatch(initialized.CodexHome, root) {
		return "", errCodexIdentity
	}
	return initialized.UserAgent, client.notify(ctx, "initialized", map[string]any{})
}

// codexThreadStatus is the status word of the thread, or "" when the answer is
// missing or names another thread.
func codexThreadStatus(ctx context.Context, client *codexClient, threadID string) string {
	var read struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := client.call(ctx, "thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &read); err != nil {
		return ""
	}
	if !strings.EqualFold(read.Thread.ID, threadID) {
		return ""
	}
	return read.Thread.Status.Type
}

// codexNewestTurn reads the newest turn of the thread, without its items. The
// status is "" when there is no turn, the method is missing or the answer is broken.
func codexNewestTurn(ctx context.Context, client *codexClient, threadID string) (status string, completedAt *int64) {
	var listed struct {
		Data []struct {
			Status      string `json:"status"`
			CompletedAt *int64 `json:"completedAt"`
		} `json:"data"`
	}
	params := map[string]any{"threadId": threadID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}
	if err := client.call(ctx, "thread/turns/list", params, &listed); err != nil || len(listed.Data) != 1 {
		return "", nil
	}
	return listed.Data[0].Status, listed.Data[0].CompletedAt
}

// codexNewestFailedTurn returns the completion time of the newest turn when it
// failed and the time is not in the future.
func codexNewestFailedTurn(ctx context.Context, client *codexClient, threadID string) (time.Time, bool) {
	status, done := codexNewestTurn(ctx, client, threadID)
	if status != "failed" || done == nil || *done > time.Now().Add(clockSkew).Unix() {
		return time.Time{}, false
	}
	return time.Unix(*done, 0), true
}

// clockSkew is how far a completion time may be ahead of this clock.
const clockSkew = time.Minute
