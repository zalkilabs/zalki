package codex

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// startedAt says whether a process start fingerprint ("seconds.microseconds")
// is the one Codex recorded: its native identity, or for a record without one
// the second written as local text.
func startedAt(fingerprint string, record daemonRecord) bool {
	if native := record.Identity; native != nil && native.Seconds != nil && native.Microseconds != nil {
		return fingerprint == fmt.Sprintf("%d.%06d", *native.Seconds, *native.Microseconds)
	}
	seconds, _, _ := strings.Cut(fingerprint, ".")
	got, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return false
	}
	want, err := time.ParseInLocation(time.ANSIC, record.Started, time.Local)
	return err == nil && want.Unix() == got
}
