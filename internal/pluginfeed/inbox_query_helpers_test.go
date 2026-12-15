package pluginfeed

import (
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

func historyForQueryTest(store bus.Store, actor, key string) ([]model.Message, error) {
	batch, err := (&bus.Service{Store: store}).ReadMessages(bus.MessageQuery{Actor: actor, Capability: key, History: true, Limit: 100, IncludeBody: true})
	return batch.Messages, err
}

func rowsForQueryTest(store bus.Store, query bus.MessageQuery) ([]model.Message, error) {
	batch, err := (&bus.Service{Store: store}).ReadMessages(query)
	return batch.Messages, err
}
