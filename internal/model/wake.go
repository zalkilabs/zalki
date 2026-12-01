package model

// WakeState describes whether an idle chat can be woken and why.
type WakeState string

const (
	WakeReady       WakeState = "ready"
	WakeNoListener  WakeState = "no listener"
	WakeUnavailable WakeState = "unavailable"
	WakeNextHook    WakeState = "next hook"
)
