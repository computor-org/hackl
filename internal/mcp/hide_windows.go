//go:build windows

package mcp

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps a console server from opening a window.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}
