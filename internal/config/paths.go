// Package config holds Hackl's file locations and the user's global settings.
// Every frontend reads the same files, so the CLI, editors and the server agree.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

var unsafeUser = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// SessionEndpoint is the lease coordinator's socket, a named pipe on Windows.
func SessionEndpoint() string {
	if runtime.GOOS != "windows" {
		return StateFile(EngineSession)
	}
	user := os.Getenv("USERNAME")
	if user == "" {
		user = os.Getenv("USER")
	}
	if user == "" {
		user = home()
	}
	return `\\.\pipe\hackl-engine-` + unsafeUser.ReplaceAllString(user, "_")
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
