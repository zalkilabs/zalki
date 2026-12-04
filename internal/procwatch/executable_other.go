//go:build !darwin && !linux

package procwatch

// Executable is not available on this platform.
func Executable(int) (string, error) { return "", ErrUnsupported }
