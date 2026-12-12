//go:build windows

package cli

import "os"

var termSignal = os.Kill
