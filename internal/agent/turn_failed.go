package agent

import (
	"context"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// TurnFailedAdapter is implemented by a client that can say, for a session
// shown as busy, when its newest turn ended with an error. It reads and changes
// nothing. The answer is false when the client is not sure, when it is slow, and
// on any problem. The time is whole seconds. The caller decides whether the
// failure came after the activity it knows of.
type TurnFailedAdapter interface {
	LastFailedTurn(ctx context.Context, v model.Session) (time.Time, bool)
}
