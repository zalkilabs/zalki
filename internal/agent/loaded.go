package agent

import (
	"context"

	"github.com/zalkilabs/zalki/internal/model"
)

// LoadedAdapter is implemented by a client that keeps its chats in a background
// service and can say whether a chat is loaded there right now. It reads and
// changes nothing. A session is in the result only when the client is sure: true when
// the chat is loaded, false when it is not. Any problem, a slow answer, a
// foreign profile or a version that was not checked leaves the session out.
type LoadedAdapter interface {
	LoadedChats(ctx context.Context, sessions []model.Session) map[string]bool
}
