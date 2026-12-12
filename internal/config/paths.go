// Package config holds Hackl's file locations and the user's global settings.
// Every frontend reads the same files, so the CLI, editors and the server agree.
package config

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func env(name string) string { return strings.TrimSpace(os.Getenv(name)) }

// Dir is the configuration folder, XDG-style on every platform.
func Dir() string {
	if x := env("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "hackl")
	}
	return filepath.Join(home(), ".config", "hackl")
}

// Path is the global config.json.
func Path() string { return filepath.Join(Dir(), "config.json") }

// StateDir holds live runtime state (pid, port, log). It is ephemeral, so the
// runtime dir comes first and the config dir is never used.
func StateDir() string {
	if x := env("XDG_RUNTIME_DIR"); x != "" {
		return filepath.Join(x, "hackl")
	}
	if x := env("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, "hackl")
	}
	return filepath.Join(home(), ".local", "state", "hackl")
}

// ModelCacheRoot matches llama.cpp's own GGUF cache so both tools share models.
func ModelCacheRoot() string {
	if x := env("LLAMACPP_CACHE_ROOT"); x != "" {
		return x
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home(), "Library", "Caches", "llama.cpp")
	}
	return filepath.Join(home(), ".cache", "llama.cpp")
}

// LlamacppHome is where an existing llama.cpp install lives.
func LlamacppHome() string {
	if x := env("LLAMACPP_HOME"); x != "" {
		return x
	}
	return filepath.Join(home(), ".local", "llama.cpp")
}

// ManagedBinRoot is where Hackl unpacks a downloaded llama.cpp release.
func ManagedBinRoot() string { return filepath.Join(home(), ".cache", "hackl", "llama.cpp") }

// StateFile names the engine's files in StateDir.
func StateFile(name string) string { return filepath.Join(StateDir(), name) }

const (
	EnginePID     = "engine.pid"
	EnginePort    = "engine.port"
	EngineState   = "engine.json"
	EngineLog     = "engine.log"
	EngineSession = "engine.sock"
)

// maxSocketPath is the shortest limit on a Unix socket path (macOS, 104
// bytes with the terminating zero).
const maxSocketPath = 100

// SessionEndpoint is the lease coordinator's Unix socket. Windows 10 and
// later support Unix sockets too, so one form serves every platform. A state
// folder too deep for a socket path moves the socket to a per-user folder in
// /tmp (the temp folder on Windows).
func SessionEndpoint() string {
	p := StateFile(EngineSession)
	if len(p) <= maxSocketPath {
		return p
	}
	sum := sha256.Sum256([]byte(p))
	base := "/tmp"
	if runtime.GOOS == "windows" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, fmt.Sprintf("hackl-%d-%x", os.Getuid(), sum[:4]))
	os.MkdirAll(dir, 0o700)
	return filepath.Join(dir, EngineSession)
}

// ReadJSON decodes file into v and reports whether it could.
func ReadJSON(file string, v any) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	return json.Unmarshal(data, v) == nil
}

// WriteJSONAtomic writes through a temp file and a rename, so a reader never
// sees half a file and the last of two writers wins.
func WriteJSONAtomic(file string, v any) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.tmp", filepath.Base(file), os.Getpid()))
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// ExpandHome resolves a leading ~.
func ExpandHome(entry string) string {
	if entry == "~" {
		return home()
	}
	if strings.HasPrefix(entry, "~/") {
		return filepath.Join(home(), entry[2:])
	}
	return entry
}

// Within reports whether candidate is root or below it.
func Within(root, candidate string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}
