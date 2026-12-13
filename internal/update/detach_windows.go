package update

import (
	"os/exec"
	"syscall"
)

const detachedProcess = 0x00000008

// detach starts the updater without a console, so closing the terminal does
// not stop a download.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP, HideWindow: true}
}
