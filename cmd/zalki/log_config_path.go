package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zalkilabs/zalki/internal/config"
	"github.com/zalkilabs/zalki/internal/logging"
)

func sameLogConfigFile(a, b string) (bool, error) {
	left, leftErr := os.Stat(a)
	right, rightErr := os.Stat(b)
	for _, err := range []error{leftErr, rightErr} {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if leftErr == nil && rightErr == nil && os.SameFile(left, right) {
		return true, nil
	}
	leftPath, err := resolvedLogPath(a)
	if err != nil {
		return false, err
	}
	rightPath, err := resolvedLogPath(b)
	return leftPath == rightPath, err
}

// Resolve the existing parent of a future target, retaining its missing suffix.
func resolvedLogPath(path string) (string, error) {
	path = filepath.Clean(path)
	var suffix []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
			return "", err
		}
		suffix = append(suffix, filepath.Base(path))
		path = filepath.Dir(path)
	}
}

// Version recovery can lack a snapshot; its flag/env sink still obeys the selector rule.
func absoluteLogPath(path string) (string, error) {
	if path == "-" {
		return path, nil
	}
	if !utf8.ValidString(path) || strings.IndexFunc(path, func(r rune) bool { return !unicode.IsGraphic(r) }) >= 0 {
		return "", errors.New("invalid log path. Use a nonempty path without control characters (including newlines) and an absolute path or valid absolute cwd")
	}
	return filepath.Abs(path)
}

// logPathUnreachable is a log path that cannot even be looked at, as behind a closed
// folder, a file where a folder belongs, or a link that goes round. Such a path cannot be
// written either, so it cannot harm a file that the log checks protect.
func logPathUnreachable(path string) bool {
	_, err := os.Stat(path)
	return err != nil && !errors.Is(err, os.ErrNotExist)
}

func customLogCheck(settings config.Settings) (doctorCheck, bool) {
	path := settings.LogFile.Value
	if settings.LogFileFromState || path == "-" || settings.LogLevel.Value == "off" || logging.CheckFile(path) == nil {
		return doctorCheck{}, false
	}
	return doctorCheck{
		Name:   "Zalki cannot write to this log file: " + plainText(path),
		Status: checkNote,
		Fix:    "give yourself write access to the private file and its folder, or choose a different log file",
	}, true
}

func checkLogConfigFile(path, configFile string) error {
	if path == "-" || logPathUnreachable(path) {
		return nil
	}
	same, err := sameLogConfigFile(path, configFile)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("--log-file points at the selected config file (%q); choose another log file", configFile)
	}
	return nil
}
