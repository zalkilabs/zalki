//go:build darwin || linux

package platform

import (
	"os"
	"os/exec"
	"syscall"
)

// GroupChild makes cmd the leader of its own process group and makes the
// cancellation of its context kill the whole group, so that nothing the child
// started outlives it. Set it before cmd starts.
func GroupChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return KillGroup(cmd.Process.Pid) }
}

// DetachChild starts cmd in a new session of its own, so it lives on after its
// parent and the parent's terminal are gone. Set it before cmd starts.
func DetachChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// KillGroup kills every process of the group whose leader is pid. It is for a
// child that was started with GroupChild or DetachChild.
func KillGroup(pid int) error {
	return syscall.Kill(-pid, syscall.SIGKILL)
}

// OwnedByUser says whether info describes a file that belongs to the user this
// process runs as.
func OwnedByUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Getuid()) //nolint:gosec // G115: getuid returns a Unix uid_t, which fits uint32.
}

// FDIsPipe says whether descriptor fd is open and is a pipe. It only looks at the
// descriptor; it never wraps or closes it, so a descriptor that the runtime holds
// for itself is not touched.
func FDIsPipe(fd int) bool {
	var stat syscall.Stat_t
	return syscall.Fstat(fd, &stat) == nil && stat.Mode&syscall.S_IFMT == syscall.S_IFIFO
}
