//go:build !darwin

package codex

// startedAt cannot compare start times on this system, so a daemon is never
// confirmed here and Zalki only prints the command.
func startedAt(string, daemonRecord) bool { return false }
