//go:build !windows

package update

import (
	"os/exec"
	"syscall"
)

// detach puts the updater in its own session, so closing the terminal does
// not stop a download.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
