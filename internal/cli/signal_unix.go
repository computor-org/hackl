//go:build !windows

package cli

import "syscall"

var termSignal = syscall.SIGTERM
