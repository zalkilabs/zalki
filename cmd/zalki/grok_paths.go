package main

import (
	"os"

	"github.com/zalkilabs/zalki/internal/adapters/grok"
	"github.com/zalkilabs/zalki/internal/config"
)

// Keep the usual command short even when the installer explicitly pins the
// default paths. Forward custom flag values from the parsed invocation only.
func configuredGrok(home string, snapshot config.Snapshot) grok.Adapter {
	defaults, _ := config.ResolvePaths(config.Inputs{Home: home, LookupEnv: func(name string) (string, bool) {
		switch name {
		case "XDG_CONFIG_HOME", "XDG_STATE_HOME":
			return os.LookupEnv(name)
		}
		return "", false
	}})
	pinned := func(path, usual config.Value[string], variable string) string {
		override := os.Getenv(variable)
		if path.Source == "flag" && (path.Value != usual.Value || override != "" && override != path.Value) {
			return path.Value
		}
		return ""
	}
	return grok.New().WithPaths(
		pinned(snapshot.Paths.ConfigFile, defaults.ConfigFile, "ZALKI_CONFIG"),
		pinned(snapshot.Paths.StateDir, defaults.StateDir, "ZALKI_STATE"))
}
