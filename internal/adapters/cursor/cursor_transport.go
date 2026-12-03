package cursor

import (
	"context"

	"github.com/zalkilabs/zalki/internal/adapters/internal/wakelisten"
	"github.com/zalkilabs/zalki/internal/model"
)

func signalCursor(ctx context.Context, message model.Message, target model.Session) model.Receipt {
	return wakelisten.Signal(ctx, wakeHint{MessageID: message.ID, Generation: target.Generation}, target, "Cursor listener")
}
