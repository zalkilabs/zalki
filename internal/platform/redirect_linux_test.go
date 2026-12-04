package platform

import "syscall"

// redirectFD makes descriptor to a copy of descriptor from.
func redirectFD(from, to int) error { return syscall.Dup3(from, to, 0) }
