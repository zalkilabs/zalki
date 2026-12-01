package bus

import (
	"path/filepath"
	"strings"
)

// ShortFolder is a session folder as the views show it: the home folder is "~",
// a folder inside it starts with "~/", any other folder is the full path. It
// compares the recorded spelling and does not resolve symlinks.
func ShortFolder(cwd, home string) string {
	if cwd == "" || !filepath.IsAbs(home) {
		return cwd
	}
	// A trailing separator is not part of a folder name, on either side.
	home = strings.TrimRight(home, string(filepath.Separator))
	folder := strings.TrimRight(cwd, string(filepath.Separator))
	if folder == home {
		return "~"
	}
	if suffix, ok := strings.CutPrefix(folder, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + suffix
	}
	return cwd
}
