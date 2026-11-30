//go:build !darwin && !linux

package platform

import (
	"errors"
	"os"
	"os/exec"
)

var errNoProcessGroups = errors.New("process groups are not supported on this operating system")

// GroupChild is not supported on this operating system: the child is left as it is.
func GroupChild(*exec.Cmd) {}

// DetachChild is not supported on this operating system: the child is left as it is.
func DetachChild(*exec.Cmd) {}

// KillGroup is not supported on this operating system.
func KillGroup(int) error { return errNoProcessGroups }

// OwnedByUser is not supported on this operating system: no file counts as the user's.
func OwnedByUser(os.FileInfo) bool { return false }

// FDIsPipe is not supported on this operating system.
func FDIsPipe(int) bool { return false }

// SilenceStdout is not supported on this operating system.
func SilenceStdout() error { return errNoProcessGroups }
