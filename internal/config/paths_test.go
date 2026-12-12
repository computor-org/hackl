package config

import (
	"runtime"
	"strings"
	"testing"
)

func TestSessionSocketStaysWithinTheUnixPathLimit(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	if got := SessionEndpoint(); got != "/run/user/1000/hackl/engine.sock" {
		t.Error(got)
	}
	if runtime.GOOS == "windows" {
		return
	}
	t.Setenv("XDG_RUNTIME_DIR", "/"+strings.Repeat("deep/", 30))
	got := SessionEndpoint()
	if len(got) > maxSocketPath || !strings.HasPrefix(got, "/tmp/hackl-") || got != SessionEndpoint() {
		t.Error(got)
	}
}
