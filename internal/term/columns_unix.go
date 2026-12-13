//go:build unix

package term

import (
	"os"
	"syscall"
	"unsafe"
)

// Columns is the width of the terminal f, or 0 when it is not one.
func Columns(f *os.File) int {
	var ws struct{ rows, cols, x, y uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return envColumns()
	}
	return int(ws.cols)
}
