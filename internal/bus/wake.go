package bus

import "github.com/zalkilabs/zalki/internal/model"

func wakeState(receive model.ReceiveCapabilities) model.WakeState {
	switch {
	case receive.IdleWake:
		return model.WakeReady
	case receive.RequiresListener:
		return model.WakeNoListener
	case receive.HookDelivery:
		return model.WakeNextHook
	default:
		return model.WakeUnavailable
	}
}
