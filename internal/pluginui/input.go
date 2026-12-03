package pluginui

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// Answer is the result of reading a confirmation.
type Answer uint8

// Confirmation outcomes.
const (
	Invalid Answer = iota
	Cancel
	Accept
)

var (
	errPluginReviewInput   = errors.New("could not read plugin install input")
	errPluginReviewTooLong = errors.New("plugin install input is too long")
)

// ReadInstallAnswer interprets bytes only. Its caller must verify a real
// terminal, write the question successfully, own signal/termios restoration and
// use one shared buffered reader across selector and confirmation operations.
// An invalid answer is not approval; the controller permits at most 3 attempts.
func ReadInstallAnswer(in *bufio.Reader, raw bool) (Answer, error) {
	if in == nil {
		return Cancel, errPluginReviewInput
	}
	if raw {
		return readPluginReviewRaw(in)
	}
	line, complete, err := ReadLine(in, 256)
	if err != nil || !complete {
		return Cancel, err
	}
	switch strings.ToLower(strings.Trim(line, " \t\r")) {
	case "y", "yes":
		return Accept, nil
	case "", "n", "no", "c", "cancel", "q":
		return Cancel, nil
	default:
		return Invalid, nil
	}
}

func readPluginReviewRaw(in *bufio.Reader) (Answer, error) {
	key, err := in.ReadByte()
	if errors.Is(err, io.EOF) {
		return Cancel, nil
	}
	if err != nil {
		return Cancel, errPluginReviewInput
	}
	switch key {
	case 'y', 'Y':
		return Accept, nil
	case '\n', '\r', 'n', 'N', 'c', 'C', 'q', 'Q', 3, 4, 0x1b:
		return Cancel, nil
	default:
		return Invalid, nil
	}
}

// ReadLine requires a complete LF-terminated line. EOF discards any
// partial answer; overlong input aborts rather than draining an unbounded stream.
// Ctrl-C/Ctrl-D/ESC cancel without treating following buffered bytes as consent.
func ReadLine(in *bufio.Reader, limit int) (string, bool, error) {
	if in == nil || limit < 1 || limit > 4096 {
		return "", false, errPluginReviewInput
	}
	line := make([]byte, 0, min(limit, 256))
	for {
		key, err := in.ReadByte()
		if errors.Is(err, io.EOF) {
			return "", false, nil
		}
		if err != nil {
			return "", false, errPluginReviewInput
		}
		if key == 3 || key == 4 || key == 0x1b {
			return "", false, nil
		}
		if key == '\n' {
			return string(line), true, nil
		}
		if len(line) == limit {
			return "", false, errPluginReviewTooLong
		}
		line = append(line, key)
	}
}

// ReadUpdateAnswer reads a confirmation or a toggle for standard access.
func ReadUpdateAnswer(keys *bufio.Reader, raw bool) (string, error) {
	if raw {
		key, err := keys.Peek(1)
		if err == nil && (key[0] == 's' || key[0] == 'S' || key[0] == 'r' || key[0] == 'R') {
			_, err = keys.ReadByte()
			return strings.ToLower(string(key)), err
		}
		answer, err := ReadInstallAnswer(keys, true)
		if answer == Accept {
			return "y", err
		}
		if answer == Cancel {
			return "", err
		}
		return "invalid", err
	}
	line, complete, err := ReadLine(keys, 256)
	if !complete {
		return "", err
	}
	return strings.ToLower(strings.Trim(line, " \t\r")), err
}
