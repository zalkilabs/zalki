// Package config resolves process-local Zalki settings without initializing a
// journal, logger, client integration or cache.
package config

import "time"

// Inputs contains invocation-local dependencies. Flags contains only explicitly
// changed flags, without their leading --. Home and Cwd are supplied by the caller.
// An empty GOOS uses the running platform and a nil LookupEnv uses os.LookupEnv.
type Inputs struct {
	Home      string
	Cwd       string
	GOOS      string
	LookupEnv func(string) (string, bool)
	Flags     map[string]string
}

// Value records the selected value and its default, file, env or flag source.
type Value[T any] struct {
	Value  T      `json:"value"`
	Source string `json:"source"`
	Origin string `json:"origin"`
}

// Paths contains absolute bootstrap paths. Resolving them has no filesystem effects.
type Paths struct {
	ConfigFile     Value[string] `json:"config_file"`
	StateDir       Value[string] `json:"state_dir"`
	ConfigDir      string        `json:"config_dir"`
	DefaultLogFile string        `json:"default_log_file"`
}

// Settings is an invocation snapshot. Duration values are typed for callers,
// which can format them with time.Duration.String in inspection output.
type Settings struct {
	AntigravityIdleWake     Value[bool]
	CodexAllowQueueFallback Value[bool]
	// CodexDaemonRestartWait and CodexDaemonCheckWait bound the restart command
	// that zalki upgrade may run for Codex, and the check of its result.
	CodexDaemonRestartWait Value[time.Duration]
	CodexDaemonCheckWait   Value[time.Duration]
	MaxBodyBytes           Value[int]
	// UnconfirmedAfter is how long a message may stay an attempt with no outcome, for a chat that is
	// gone, before it gets the outcome "unknown". Zero turns it off.
	UnconfirmedAfter Value[time.Duration]
	LogLevel         Value[string]
	LogFile          Value[string]
	// LogFileFromState preserves lazy initialization of the default state sink,
	// including an explicitly empty log-file override.
	LogFileFromState bool
	RetiredOlderThan Value[time.Duration]
	// BusyStaleAfter and InactiveWarningAfter are the times after which a session
	// is said to show no activity. Zero turns them off.
	BusyStaleAfter       Value[time.Duration]
	InactiveWarningAfter Value[time.Duration]
	// HideIdleAfter is the idle time after which the lists leave out a session of unknown liveness.
	HideIdleAfter Value[time.Duration]
	// WakesPerPair and WakesPerReceiver are the most messages in one hour that may
	// wake an idle chat: from one sender (on by default), and from all senders
	// together (off by default, for a user who wants to protect one busy chat).
	// Zero means no limit.
	WakesPerPair     Value[int]
	WakesPerReceiver Value[int]
	// AntigravityWakesPerHour is an extra limit of the Antigravity wake helper, per chat.
	AntigravityWakesPerHour Value[int]
	// AntigravityHelperStartWait is how long the start of the Antigravity wake helper
	// waits for the helper to report. It ends as soon as the helper is up.
	AntigravityHelperStartWait Value[time.Duration]
	// SendsPerPair and SendsPerReceiver are the most messages in one hour that a session takes from
	// one sender and from all senders. The owner may raise them to the maximum in the model package.
	SendsPerPair     Value[int]
	SendsPerReceiver Value[int]
	// WatchExpireAfter is how long a new completion watch stays armed.
	WatchExpireAfter Value[time.Duration]
	// LogMaxFileBytes and LogOldFiles bound the log file and the number of rotated files.
	LogMaxFileBytes Value[int]
	LogOldFiles     Value[int]
	// FeedWriteTimeout is the pipe-write allowance per plugin feed write attempt.
	FeedWriteTimeout Value[time.Duration]
	// PluginInstallTimeout stops a plugin build that runs too long.
	PluginInstallTimeout Value[time.Duration]
}

// Snapshot owns resolved values without retaining environment or flag maps.
type Snapshot struct {
	Paths      Paths
	Settings   Settings
	FileExists bool
}
