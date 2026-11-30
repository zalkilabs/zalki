package main

import (
	"github.com/zalkilabs/zalki/internal/bus"
	"github.com/zalkilabs/zalki/internal/model"
)

// The doctor says, for each client that is found, what Zalki can do with its
// chats: whether a chat can reply, how a message reaches a busy chat, and
// whether an idle chat is woken. The words come from the capabilities of the
// client, never from the text of another finding.

// repliesLimited says whether a finding of the client can stop the tools of its chats.
func repliesLimited(checks []doctorCheck, kind string) bool {
	for _, check := range checks {
		if check.Kind == kind && check.Reply {
			return true
		}
	}
	return false
}

// supportCheck is the line "Label: reply: ...; while busy: ...; when idle: ...".
// A client report that says nothing about delivery gets no line.
func supportCheck(client bus.AgentDiagnostic, repliesLimited bool) (doctorCheck, bool) {
	if client.Wake == "" && client.Receive.BusyDelivery == "" {
		return doctorCheck{}, false
	}
	reply := "yes"
	if repliesLimited {
		reply = "needs a permission rule"
	}
	return doctorCheck{
		Name:   client.Label + ": reply: " + reply + "; while busy: " + busyWords(client.Receive.BusyDelivery) + "; when idle: " + idleWords(client.Wake),
		Status: checkOK,
	}, true
}

// busyWords says when a message reaches a chat that is working.
func busyWords(timing model.DeliveryTiming) string {
	switch timing {
	case model.DeliveryBetweenTools:
		return "between tool calls"
	case model.DeliveryNextTurn:
		return "at the next turn"
	case model.DeliveryNextHook:
		return "at the chat's next step"
	case model.DeliveryNotification:
		return "with a notification"
	}
	return plainText(string(timing))
}

// idleWords says what happens to a message for a chat that is idle.
func idleWords(state model.WakeState) string {
	switch state {
	case model.WakeReady:
		return "wakes the chat"
	case model.WakeNoListener:
		return "wakes the chat only while its listener runs"
	case model.WakeUnavailable:
		return "cannot wake the chat now"
	case model.WakeNextHook:
		return "waits for the chat's next step"
	}
	return plainText(string(state))
}
