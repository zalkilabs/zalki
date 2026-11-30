package antigravity

import (
	"os"
	"path/filepath"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/clientconfig"
)

// helperCommand is the one command a chat runs to start its wake helper: the
// zalki binary that runs the hooks, the pinned arguments of this installation and
// "agy-listen --start". The helper refuses every other form, so the command must
// be exactly this, and the same on every start (the user can allow it once).
func helperCommand(configFile, stateDir string) string {
	return clientconfig.ListenCommand(hookBinary(), []string{"--config", configFile, "--state", stateDir}, "agy-listen", "--start")
}

// hookBinary is the zalki binary that this hook runs as, by the path the hook
// command gave it.
func hookBinary() string {
	if len(os.Args) > 0 && filepath.IsAbs(os.Args[0]) {
		return os.Args[0]
	}
	exe, err := os.Executable()
	if err != nil {
		return "zalki"
	}
	return exe
}

// offerText asks the chat to start the helper. Only the user answers a
// permission question; the model must not work around a refusal.
func offerText(command string) string {
	return "Zalki can wake this chat when a message arrives while it is idle. To allow that, run this exact command once, outside the terminal sandbox: " + command +
		" If agy asks the user for permission, the user decides: do not retry after a refusal, do not change permissions, and never change the command. " +
		"It prints ZALKI_AGY_WAKE_READY when it works; if it prints ZALKI_AGY_WAKE_FAILED and a reason, tell the user the reason once and do not run it again."
}

// offerPart is the text for this model call, or nothing when the chat is not to
// be asked now.
func offerPart(host agent.HookHost) string {
	offerer, ok := host.(agent.ListenerOfferHost)
	if !ok {
		return ""
	}
	offer := offerer.OfferListener()
	if !offer.Offered {
		return ""
	}
	return offerText(helperCommand(offer.ConfigFile, offer.StateDir))
}
