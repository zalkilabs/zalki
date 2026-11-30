package platform

import (
	"os"
	"syscall"
)

// SilenceStdout points descriptor 1 at the null device, so that a later write to
// standard output goes nowhere, also when its reader has gone.
func SilenceStdout() error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer null.Close() //nolint:errcheck // The copy on descriptor 1 stays open.
	return syscall.Dup3(int(null.Fd()), 1, 0)
}
