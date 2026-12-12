package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionSocketStaysWithinTheUnixPathLimit(t *testing.T) {
	short := filepath.Join(string(filepath.Separator)+"run", "user", "1000")
	t.Setenv("XDG_RUNTIME_DIR", short)
	if got := SessionEndpoint(); got != filepath.Join(short, "hackl", "engine.sock") {
		t.Error(got)
	}
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(os.TempDir(), strings.Repeat("deep_", 30)))
	got := SessionEndpoint()
	if len(got) > maxSocketPath || !strings.Contains(filepath.ToSlash(got), "/hackl-") || got != SessionEndpoint() {
		t.Error(got)
	}
}
