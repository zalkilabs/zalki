package agent

import (
	"context"

	"github.com/zalkilabs/zalki/internal/model"
)

// TurnFailedAdapter is implemented by a client that can say, for a session
// shown as busy, that its newest turn ended with an error after the last
// activity Zalki stored for it. It reads and changes nothing. The answer is
// false when the client is not sure, when it is slow, and on any problem.
type TurnFailedAdapter interface {
	LastTurnFailed(ctx context.Context, v model.Session) bool
}
