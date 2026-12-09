package bus

import (
	"errors"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

var errFoundWakeReply = errors.New("found the committed reply for this wake")

func matchesWakeReply(parent, reply model.Message) bool {
	return reply.ReplyTo == parent.ID && reply.From == parent.To && reply.To == parent.From &&
		reply.Status.Valid() && reply.Status != model.StatusNotSent && reply.ID == replyID(reply.From, parent.ID, reply.Body)
}

// Most wakes finish within a few journal events. Check that body-free window
// first. A delayed wake or a rotated event stream can still prove the exact
// reply from the durable message records, even if its event has expired.
func durableListenerResponse(s Store, parent model.Message) (agent.ListenerMessageEvent, error) {
	if event, found := recentListenerResponse(s, parent); found {
		return event, nil
	}
	_, err := s.eachReadableMessage(func(m model.Message) error {
		if matchesWakeReply(parent, m) {
			return errFoundWakeReply
		}
		return nil
	})
	if errors.Is(err, errFoundWakeReply) {
		return agent.ListenerMessageReplied, nil
	}
	return agent.ListenerMessageAcknowledged, err
}

func recentListenerResponse(s Store, parent model.Message) (agent.ListenerMessageEvent, bool) {
	const recent = 32
	window, raw, err := (commitWriter{dir: s.dir}).readMetadata()
	if err != nil || raw == nil {
		return 0, false
	}
	for seq := window.Last; seq >= window.First && window.Last-seq < recent; seq-- {
		event, err := readEventAt(s, window.Epoch, seq)
		if err != nil {
			break
		}
		if result, found := wakeResponseAt(s, parent, event.Message); found {
			return result, true
		}
	}
	return 0, false
}

func wakeResponseAt(s Store, parent model.Message, m *model.EventMessage) (agent.ListenerMessageEvent, bool) {
	if m == nil {
		return 0, false
	}
	if m.ID == parent.ID && m.Previous == "" {
		return agent.ListenerMessageAcknowledged, true
	}
	if m.ReplyTo != parent.ID {
		return 0, false
	}
	reply, err := s.message(m.ID)
	return agent.ListenerMessageReplied, err == nil && matchesWakeReply(parent, reply)
}
