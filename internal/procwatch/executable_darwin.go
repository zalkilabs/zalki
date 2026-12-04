package procwatch

import (
	"encoding/binary"
	"errors"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Executable returns the file that process pid was started from, with symbolic
// links resolved. It reads the kernel's argument block of the process, so it
// works for a process of the same user only.
func Executable(pid int) (string, error) {
	if pid <= 0 {
		return "", errUnknownProcess
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	// The block starts with the argument count (an int32), then the path of the
	// executable up to its first NUL byte.
	if len(raw) <= 4 || binary.LittleEndian.Uint32(raw[:4]) == 0 {
		return "", errors.New("process arguments unavailable")
	}
	path := raw[4:]
	end := 0
	for end < len(path) && path[end] != 0 {
		end++
	}
	if end == 0 || end == len(path) {
		return "", errors.New("process executable unavailable")
	}
	return filepath.EvalSymlinks(string(path[:end]))
}
