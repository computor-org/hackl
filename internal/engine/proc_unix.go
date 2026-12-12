//go:build !windows

package engine

import (
	"os/exec"
	"syscall"
)

// Alive reports a running process.
func Alive(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }

func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

func kill(pid int) { syscall.Kill(pid, syscall.SIGKILL) }

// detach keeps the server out of the terminal's process group, so Ctrl-C in
// the CLI does not kill a server other clients share.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
