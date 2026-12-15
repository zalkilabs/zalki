package codex

import (
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func rowsForQueryTest(store bus.Store, query bus.MessageQuery) ([]model.Message, error) {
	batch, err := (&bus.Service{Store: store}).ReadMessages(query)
	return batch.Messages, err
}
