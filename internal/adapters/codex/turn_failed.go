package codex

import (
	"context"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var _ agent.TurnFailedAdapter = Adapter{}

// LastTurnFailed tells whether the newest turn of the thread ended with an
// error after the last activity Zalki stored for the session. The app-server
// must say systemError for the thread, and its newest turn must be failed, with
// a completion time (whole Unix seconds) that is not before that activity and
// not in the future. The same second counts: a failure and the hook that came
// just before it often share one, and a newer turn would have cleared the error
// status. Idle,
// completed and interrupted do not count: idle says nothing about the same chat
// in another Codex process, and the turn list can call a running turn
// interrupted. The questions only read.
func (a Adapter) LastTurnFailed(ctx context.Context, v model.Session) bool {
	threadID, err := model.UUID(v.NativeID)
	root := codexConfigRoot(v)
	active, parsed := time.Parse(time.RFC3339Nano, v.UpdatedAt)
	if err != nil || root == "" || parsed != nil {
		return false
	}
	endpoint, err := inspectCodexControl(root)
	if err != nil {
		return false
	}
	client, err := newCodexClient(ctx, endpoint)
	if err != nil {
		return false
	}
	defer client.Close()
	if err := initializeCodexRead(ctx, client, root, a.clientVersion); err != nil {
		return false
	}
	return codexThreadStatus(ctx, client, threadID) == "systemError" && codexNewestTurnFailed(ctx, client, threadID, active.Unix())
}

// initializeCodexRead opens a read-only exchange. It names the client, and it
// refuses an app-server that belongs to another Codex profile.
func initializeCodexRead(ctx context.Context, client *codexClient, root, clientVersion string) error {
	var initialized struct {
		CodexHome string `json:"codexHome"`
	}
	if err := client.call(ctx, "initialize", map[string]any{
		"clientInfo": map[string]string{"name": "zalki", "version": clientVersion},
	}, &initialized); err != nil {
		return err
	}
	if !codexPathsMatch(initialized.CodexHome, root) {
		return errCodexIdentity
	}
	return client.notify(ctx, "initialized", map[string]any{})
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

// codexNewestTurnFailed tells whether the newest turn of the thread failed at or
// after the given Unix second.
func codexNewestTurnFailed(ctx context.Context, client *codexClient, threadID string, since int64) bool {
	status, done := codexNewestTurn(ctx, client, threadID)
	return status == "failed" && done != nil && *done >= since && *done <= time.Now().Add(clockSkew).Unix()
}

// clockSkew is how far a completion time may be ahead of this clock.
const clockSkew = time.Minute
