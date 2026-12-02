// Package termtext makes owner-facing text safe to show in a terminal: it keeps
// printable text as it is, quotes what is not printable, and quotes a value so
// that a printed command works when it is pasted into a shell. It uses only the
// standard library.
package termtext

import (
	"strconv"
	"strings"
	"unicode"
)

// Plain shows text safely: anything not printable is quoted.
func Plain(value string) string {
	if strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(value)
	}
	return value
}

// Lines keeps real line breaks and makes each line safe on its own.
func Lines(value string) string {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = Plain(line)
	}
	return strings.Join(lines, "\n")
}

// ShellQuote returns value as one POSIX shell word, so a printed command
// works when pasted, whatever the path holds.
func ShellQuote(value string) string {
	if value != "" && !strings.ContainsFunc(value, shellUnsafeRune) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// shellUnsafeRune: any character outside letters, digits and /._-+@:,=.
func shellUnsafeRune(r rune) bool {
	safe := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+@:,=", r)
	return !safe
}
