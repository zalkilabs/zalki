package config

import "fmt"

// SettingError is a problem with one setting, or with the config file as a
// whole when Key is empty. Error returns the exact text that the command line
// has always printed; the fields let a command write its own words.
type SettingError struct {
	// Key is the name of the setting, such as "logging.level".
	Key string
	// Problem says what is wrong, Fix what to do about it.
	Problem, Fix string
	// File and Line say where in the config file the problem is. They are empty
	// when the value comes from a flag or an environment variable.
	File string
	Line int
	// ValidKeys lists the settings that exist; it is set only for an unknown key.
	ValidKeys []string
	text      string
}

func (e *SettingError) Error() string { return e.text }

// fileProblem is a problem found at a line of the config file.
func fileProblem(path string, line int, key, problem, fix string) *SettingError {
	text := fmt.Sprintf("%s line %d: %s. %s", path, line, problem, fix)
	if key != "" {
		text = fmt.Sprintf("%s line %d, key %q: %s. %s", path, line, key, problem, fix)
	}
	return &SettingError{Key: key, Problem: problem, Fix: fix, File: path, Line: line, text: text}
}
