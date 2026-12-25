package config

import (
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
)

// Load resolves one immutable snapshot. A missing selected file uses defaults.
// File structure is checked strictly before flag/env overrides are applied.
func Load(input Inputs) (Snapshot, error) {
	input = captureInputs(input)
	paths, err := ResolvePaths(input)
	if err != nil {
		return Snapshot{}, err
	}
	raw, exists, err := readConfig(paths.ConfigFile.Value)
	if err != nil {
		return Snapshot{Paths: paths}, err
	}
	return loadContent(input, paths, raw, exists)
}

// loadContent shares strict decoding and source resolution with the editor.
// The selected path stays unchanged so relative values resolve against it.
func loadContent(input Inputs, paths Paths, raw []byte, exists bool) (Snapshot, error) {
	result := Snapshot{Paths: paths, FileExists: exists}
	content := fileContent{path: paths.ConfigFile.Value, raw: raw, locations: map[string]int{}}
	var file fileSettings
	var err error
	if exists {
		file, err = decodeConfig(content)
		if err != nil {
			return result, err
		}
	}
	values := fileValues(file)
	result.Settings, err = resolveSettings(input, paths, content, values)
	if err == nil {
		err = resolveBoundedSettings(content, values, &result.Settings)
	}
	return result, err
}

func captureInputs(input Inputs) Inputs {
	env := map[string]string{}
	for _, key := range []string{"ZALKI_CONFIG", "ZALKI_STATE", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "ZALKI_LOG_LEVEL", "ZALKI_LOG_FILE"} {
		env[key] = environment(input, key)
	}
	input.LookupEnv = func(key string) (string, bool) { value, ok := env[key]; return value, ok }
	input.Flags = maps.Clone(input.Flags)
	return input
}

func fileValues(file fileSettings) map[string]string {
	values := map[string]string{}
	if file.Antigravity.IdleWake != nil {
		values["antigravity.idle_wake"] = strconv.FormatBool(*file.Antigravity.IdleWake)
	}
	if file.Codex.AllowQueueFallback != nil {
		values["codex.allow_queue_fallback"] = strconv.FormatBool(*file.Codex.AllowQueueFallback)
	}
	if file.Messages.MaxBodyBytes != nil {
		values["messages.max_body_bytes"] = strconv.Itoa(*file.Messages.MaxBodyBytes)
	}
	for key, value := range map[string]*int{
		"antigravity.wakes_per_hour": file.Antigravity.WakesPerHour,
		"logging.max_file_bytes":     file.Logging.MaxFileBytes, "logging.old_files": file.Logging.OldFiles,
		"sends.per_pair_per_hour": file.Sends.PerPairPerHour, "sends.per_receiver_per_hour": file.Sends.PerReceiverPerHour,
		"wakes.per_pair_per_hour": file.Wakes.PerPairPerHour, "wakes.per_receiver_per_hour": file.Wakes.PerReceiverPerHour,
	} {
		if value != nil {
			values[key] = strconv.Itoa(*value)
		}
	}
	for key, value := range map[string]*string{
		"logging.level": file.Logging.Level, "logging.file": file.Logging.File,
		"antigravity.helper_start_wait":   file.Antigravity.HelperStartWait,
		"codex.daemon_check_wait":         file.Codex.DaemonCheckWait,
		"codex.daemon_restart_wait":       file.Codex.DaemonRestartWait,
		"messages.unconfirmed_after":      file.Messages.UnconfirmedAfter,
		"plugins.feed_write_timeout":      file.Plugins.FeedWriteTimeout,
		"prune.retired_older_than":        file.Prune.RetiredOlderThan,
		"list.hide_idle_after":            file.List.HideIdleAfter,
		"sessions.busy_stale_after":       file.Sessions.BusyStaleAfter,
		"sessions.inactive_warning_after": file.Sessions.InactiveWarningAfter,
		"plugins.install_timeout":         file.Plugins.InstallTimeout,
		"watches.expire_after":            file.Watches.ExpireAfter,
	} {
		if value != nil {
			values[key] = *value
		}
	}
	return values
}

func selectValue(input Inputs, content fileContent, file map[string]string, key, flag, variable, fallback string) Value[string] {
	if value, changed := input.Flags[flag]; changed {
		return Value[string]{Value: value, Source: "flag", Origin: "--" + flag}
	}
	if value := environment(input, variable); value != "" {
		return Value[string]{Value: value, Source: "env", Origin: variable}
	}
	return fileValue(content, file, key, fallback)
}

func fileValue(content fileContent, file map[string]string, key, fallback string) Value[string] {
	if value, present := file[key]; present {
		return Value[string]{Value: value, Source: "file", Origin: content.path + "#" + key}
	}
	return Value[string]{Value: fallback, Source: "default", Origin: "default " + key}
}

func resolveSettings(input Inputs, paths Paths, content fileContent, file map[string]string) (Settings, error) {
	var result Settings
	queueFallback := fileValue(content, file, "codex.allow_queue_fallback", "false")
	result.CodexAllowQueueFallback = Value[bool]{Value: queueFallback.Value == "true", Source: queueFallback.Source, Origin: queueFallback.Origin}
	idleWake := fileValue(content, file, "antigravity.idle_wake", "true")
	result.AntigravityIdleWake = Value[bool]{Value: idleWake.Value == "true", Source: idleWake.Source, Origin: idleWake.Origin}
	body := fileValue(content, file, "messages.max_body_bytes", strconv.Itoa(model.MaxMessageBodyBytes))
	bytes, err := strconv.Atoi(body.Value)
	if err != nil || bytes < 1 || bytes > model.MaxMessageBodyBytes {
		return result, settingError(content, "messages.max_body_bytes", body, "body limit is out of range", "Set messages.max_body_bytes to an integer from 1 through 16384")
	}
	result.MaxBodyBytes = Value[int]{Value: bytes, Source: body.Source, Origin: body.Origin}
	level := selectValue(input, content, file, "logging.level", "log-level", "ZALKI_LOG_LEVEL", "info")
	level.Value = strings.ToLower(level.Value)
	switch level.Value {
	case "debug", "info", "warn", "error", "off":
		result.LogLevel = level
	default:
		return result, settingError(content, "logging.level", level, "invalid log level", "Use debug, info, warn, error, or off")
	}
	result.LogFile, result.LogFileFromState, err = resolveLogFile(input, paths, content, file)
	if err != nil {
		return result, err
	}
	retention := fileValue(content, file, "prune.retired_older_than", "168h")
	duration, err := time.ParseDuration(retention.Value)
	if err != nil || duration < 0 {
		return result, settingError(content, "prune.retired_older_than", retention, "invalid retired-session retention", "Use a nonnegative Go duration no greater than 2562047h47m16.854775807s")
	}
	result.RetiredOlderThan = Value[time.Duration]{Value: duration, Source: retention.Source, Origin: retention.Origin}
	result.CodexDaemonRestartWait, err = daemonWait(content, file, "codex.daemon_restart_wait", "7m")
	if err != nil {
		return result, err
	}
	result.CodexDaemonCheckWait, err = daemonWait(content, file, "codex.daemon_check_wait", "15s")
	if err != nil {
		return result, err
	}
	result.BusyStaleAfter, err = sessionLimit(content, file, "sessions.busy_stale_after", "30m")
	if err != nil {
		return result, err
	}
	result.InactiveWarningAfter, err = sessionLimit(content, file, "sessions.inactive_warning_after", "4h")
	if err != nil {
		return result, err
	}
	result.HideIdleAfter, err = sessionLimit(content, file, "list.hide_idle_after", "72h")
	if err != nil {
		return result, err
	}
	result.UnconfirmedAfter, err = sessionLimit(content, file, "messages.unconfirmed_after", "30m")
	if err != nil {
		return result, err
	}
	result.WakesPerPair, err = wakeLimit(content, file, "wakes.per_pair_per_hour", defaultWakesPerPair)
	if err != nil {
		return result, err
	}
	result.WakesPerReceiver, err = wakeLimit(content, file, "wakes.per_receiver_per_hour", defaultWakesPerReceiver)
	return result, err
}

// maxDaemonWait is the longest time zalki upgrade may be asked to wait.
const maxDaemonWait = 10 * time.Minute

// daemonWait reads one of the times zalki upgrade waits for a Codex daemon restart.
func daemonWait(content fileContent, file map[string]string, key, fallback string) (Value[time.Duration], error) {
	raw := fileValue(content, file, key, fallback)
	duration, err := time.ParseDuration(raw.Value)
	if err != nil || duration <= 0 || duration > maxDaemonWait {
		return Value[time.Duration]{}, settingError(content, key, raw, "invalid time", "Use a Go duration above 0 and at most 10m, such as 60s")
	}
	return Value[time.Duration]{Value: duration, Source: raw.Source, Origin: raw.Origin}, nil
}

// sessionLimit reads one of the "no activity" times. Zero turns it off.
func sessionLimit(content fileContent, file map[string]string, key, fallback string) (Value[time.Duration], error) {
	raw := fileValue(content, file, key, fallback)
	duration, err := time.ParseDuration(raw.Value)
	if err != nil || duration < 0 {
		return Value[time.Duration]{}, settingError(content, key, raw, "invalid time", "Use a nonnegative Go duration such as 30m or 4h; 0 turns it off")
	}
	return Value[time.Duration]{Value: duration, Source: raw.Source, Origin: raw.Origin}, nil
}

// Wake limits: the defaults and the most a setting may ask for. Zero turns a limit off.
// The limit per sender is on by default; the limit for all senders together is off by default.
const (
	defaultWakesPerPair     = 20
	defaultWakesPerReceiver = 0
	maxWakesPerHour         = 1000
)

func wakeLimit(content fileContent, file map[string]string, key string, fallback int) (Value[int], error) {
	raw := fileValue(content, file, key, strconv.Itoa(fallback))
	limit, err := strconv.Atoi(raw.Value)
	if err != nil || limit < 0 || limit > maxWakesPerHour {
		return Value[int]{}, settingError(content, key, raw, "wake limit is out of range", "Set "+key+" to an integer from 0 through "+strconv.Itoa(maxWakesPerHour)+"; 0 turns the limit off")
	}
	return Value[int]{Value: limit, Source: raw.Source, Origin: raw.Origin}, nil
}

func resolveLogFile(input Inputs, paths Paths, content fileContent, file map[string]string) (Value[string], bool, error) {
	value := selectValue(input, content, file, "logging.file", "log-file", "ZALKI_LOG_FILE", "")
	if value.Value == "" {
		value.Value = paths.DefaultLogFile
		value.Origin += " (derived from state_dir)"
		return value, true, nil
	}
	if value.Value == "-" {
		return value, false, nil
	}
	base := input.Cwd
	if value.Source == "file" {
		base = paths.ConfigDir
	}
	abs, err := absolutePath(value.Value, base)
	if err != nil {
		return value, false, settingError(content, "logging.file", value, "invalid log path", "Use a nonempty path without control characters (including newlines) and an absolute path or valid absolute cwd")
	}
	value.Value = filepath.Clean(abs)
	return value, false, nil
}

func settingError(content fileContent, key string, value Value[string], problem, fix string) error {
	if value.Source == "file" {
		return content.atKey(key, problem, fix)
	}
	return &SettingError{Key: key, Problem: problem, Fix: fix, text: fmt.Sprintf("%s, key %s: %s. %s", value.Origin, key, problem, fix)}
}
