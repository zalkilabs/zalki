package procwatch

import (
	"os"
	"path/filepath"
	"strconv"
)

// Executable returns the file that process pid was started from, with symbolic
// links resolved.
func Executable(pid int) (string, error) {
	if pid <= 0 {
		return "", os.ErrInvalid
	}
	path, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}
