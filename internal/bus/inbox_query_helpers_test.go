package bus

import (
	"github.com/zalkilabs/zalki/internal/model"
)

func historyForQueryTest(store Store, actor, key string) ([]model.Message, error) {
	batch, err := (&Service{Store: store}).ReadMessages(MessageQuery{Actor: actor, Capability: key, History: true, Limit: 100, IncludeBody: true})
	return batch.Messages, err
}

func rowsForQueryTest(store Store, query MessageQuery) ([]model.Message, error) {
	batch, err := (&Service{Store: store}).ReadMessages(query)
	return batch.Messages, err
}
