package agent

import (
	"context"

	"github.com/zalkilabs/zalki/internal/model"
)

// ArchivedAdapter is implemented by a client that lets its user archive a chat
// and can say, for sure, that a chat was archived. It reads and changes nothing.
// A session is in the result, with true, only when the client has proof that the
// chat is archived. A session that is not in the result may be archived or not:
// a problem, a slow answer, a foreign profile or a version that was not checked
// all leave it out.
type ArchivedAdapter interface {
	ArchivedChats(ctx context.Context, sessions []model.Session) map[string]bool
}
