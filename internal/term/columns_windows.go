package term

import (
	"os"
	"syscall"
	"unsafe"
)

var getConsoleInfo = syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleScreenBufferInfo")

// Columns is the width of the console f, or 0 when it is not one.
func Columns(f *os.File) int {
	var info struct {
		size, cursor          [2]int16
		attributes            uint16
		left, top, right, bot int16
		maxSize               [2]int16
	}
	if r, _, _ := getConsoleInfo.Call(f.Fd(), uintptr(unsafe.Pointer(&info))); r == 0 {
		return envColumns()
	}
	return int(info.right-info.left) + 1
}
