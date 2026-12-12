package policy

import (
	"slices"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/config"
)

// Scope is how far an approval for a command prefix reaches.
type Scope string

const (
	Once    Scope = "once"
	Session Scope = "session"
	Always  Scope = "always"
)

// ParseScope falls back to Once for anything unknown.
func ParseScope(s string) Scope {
	switch Scope(s) {
	case Session, Always:
		return Scope(s)
	}
	return Once
}

// Session approvals live as long as the process: a CLI REPL, an editor
// connection or a server.
var (
	sessionMu      sync.Mutex
	sessionAllowed = map[string]bool{}
)

// AllowForSession remembers prefix until the process exits.
func AllowForSession(prefix string) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	sessionAllowed[prefix] = true
}

// ClearSessionApprovals forgets the session approvals.
func ClearSessionApprovals() {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	clear(sessionAllowed)
}

// Persistent approvals sit in the user's global config (commands.allow),
// never in a project file, so a repository cannot pre-approve its own commands.

// LoadAllowedCommands reads commands.allow from the global config.
func LoadAllowedCommands() []string {
	var file struct {
		Commands struct {
			Allow []any `json:"allow"`
		} `json:"commands"`
	}
	config.ReadJSON(config.Path(), &file)
	var out []string
	for _, item := range file.Commands.Allow {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// PersistAllowedCommand adds prefix to commands.allow and keeps the rest of
// the config as it is.
func PersistAllowedCommand(prefix string) error {
	file := map[string]any{}
	config.ReadJSON(config.Path(), &file)
	commands, _ := file["commands"].(map[string]any)
	if commands == nil {
		commands = map[string]any{}
	}
	allow := LoadAllowedCommands()
	if !slices.Contains(allow, prefix) {
		allow = append(allow, prefix)
	}
	slices.Sort(allow)
	commands["allow"] = allow
	file["commands"] = commands
	return config.WriteJSONAtomic(config.Path(), file)
}

// AllowedPrefixes joins persistent and session approvals.
func AllowedPrefixes() map[string]bool {
	out := map[string]bool{}
	for _, p := range LoadAllowedCommands() {
		out[p] = true
	}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	for p := range sessionAllowed {
		out[p] = true
	}
	return out
}
