package grok

import (
	"encoding/json"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

// Keep the exact parent while the helper writes. During that interval a
// reply, or an acknowledgement followed by a turn boundary, can already arrive.
// Only a successful write makes its accumulated response eligible for re-arm.
func (Adapter) ListenerMessage(v model.SessionView, id string, event agent.ListenerMessageEvent) (json.RawMessage, error) {
	c := readCycle(v.ListenerState)
	if c.Phase == wakeCodeIssued && event == agent.ListenerWakePreparing {
		return wakeCycle{Phase: wakePrinting, MessageID: id, AfterPrint: wakeWaiting}.encode(), nil
	}
	if c.MessageID == "" || c.MessageID != id {
		return nil, nil
	}
	switch event {
	case agent.ListenerWakePreparing:
		// Revalidating a bound parent leaves its accumulated response intact.
	case agent.ListenerWakePrinted:
		if c.Phase == wakePrinting {
			return recordedWake(c.AfterPrint, id), nil
		}
	case agent.ListenerWakeAborted:
		if c.Phase == wakePrinting {
			return wakeCycle{Phase: wakeStopped}.encode(), nil
		}
	case agent.ListenerMessageReplied:
		return c.withResponse(wakeReady), nil
	case agent.ListenerMessageAcknowledged:
		if c.Phase == wakeWaiting || c.AfterPrint == wakeWaiting {
			return c.withResponse(wakeAcknowledged), nil
		}
	}
	return nil, nil
}

func (c wakeCycle) withResponse(phase wakePhase) json.RawMessage {
	if c.Phase == wakePrinting {
		c.AfterPrint = phase
		return c.encode()
	}
	return recordedWake(phase, c.MessageID)
}

func recordedWake(phase wakePhase, id string) json.RawMessage {
	if phase == wakeReady {
		return wakeCycle{Phase: phase}.encode()
	}
	return wakeCycle{Phase: phase, MessageID: id}.encode()
}
