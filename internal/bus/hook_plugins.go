package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/zalkilabs/zalki/internal/agent"
	"github.com/zalkilabs/zalki/internal/model"
)

type pluginStartupFormat func(JournalView, string, model.Session, bool, func(string) (bool, error)) (string, error)

const pluginStartupUnavailable = "Plugins with access to this session: unavailable. Run: zalki plugins list"
const startupTooLarge = "Zalki setup instructions are too large. Shorten the configured paths, then start a new chat."

var errPluginStartupSize = errors.New(startupTooLarge)

func currentPluginStartup(view JournalView, s Store, current model.Session, format pluginStartupFormat, reserve bool, fits func(string) (bool, error)) string {
	if _, valid := decodeSessionPluginPolicy(current); !valid {
		current.PluginPolicy = nil
	}
	if format == nil {
		return pluginStartupUnavailable
	}
	text, err := format(view, s.dir, current, reserve, fits)
	if err != nil {
		s.logEvent(slog.LevelWarn, "plugin.startup_unavailable", eventData{Actor: current.ID})
	}
	if text == "" {
		return pluginStartupUnavailable
	}
	return text
}

// told returns the capability a chat is told at its start. A client that names
// its tool calls is told none: nothing is written into its chat that could be
// copied from a transcript.
func told(hooks agent.HookAdapter, key string) string {
	if _, named := hooks.(agent.CallSourceAdapter); named {
		return ""
	}
	return key
}

func (s *Service) sessionStartupOutput(hooks agent.HookAdapter, current model.Session, key string, reserve bool, output io.Writer, traces ...*hookTrace) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	key = told(hooks, key)
	startup := agent.StartupContext{Actor: current.ID, Capability: key, StateDir: s.Store.dir, ConfigFile: s.Store.configFile, Instructions: startupInstructions(current.ID, key), Executable: binary}
	base, err := encodeStartupOutput(hooks, startup)
	if err != nil {
		return err
	}
	var selected []byte
	err = WithJournalWrite(s.Store, func(view JournalView) error {
		fresh, err := sessionUnderFence(s.Store, current.ID, sessionFence{actor: current.ID, kind: current.Kind, generation: current.Generation, bound: true})
		if err != nil {
			return err
		}
		initializeListenerCycle(s.Store, current, fresh, reserve)
		fits := func(text string) (bool, error) {
			with := startup
			with.Instructions += "\n" + text
			raw, err := encodeStartupOutput(hooks, with)
			if err != nil {
				return false, err
			}
			if len(text) > 2048 || len(raw)-len(base) > 2048 || len(raw) > hookContextBytes {
				return false, nil
			}
			selected = raw
			return true, nil
		}
		text := currentPluginStartup(view, s.Store, fresh, s.PluginStartup, reserve, fits)
		ok, err := fits(text)
		if err != nil {
			return err
		}
		if !ok {
			return errPluginStartupSize
		}
		return nil
	})
	if errors.Is(err, errPluginStartupSize) {
		_, _ = fmt.Fprintln(os.Stderr, startupTooLarge)
		return nil
	}
	if err != nil {
		return err
	}
	if len(traces) > 0 {
		traces[0].stage = "output"
	}
	n, err := output.Write(selected)
	if err == nil && n != len(selected) {
		return io.ErrShortWrite
	}
	return err
}

func encodeStartupOutput(hooks agent.HookAdapter, startup agent.StartupContext) ([]byte, error) {
	result, err := hooks.StartupOutput(startup)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(result)
	return append(raw, '\n'), err
}
