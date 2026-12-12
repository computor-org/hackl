package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Settings are the resolved options every frontend shares. Precedence: the
// global config, the project's .hackl/config.json, HACKL_* variables, then
// flags. Isolation and private paths come from the global config and the
// environment only: a checked-out repository must not loosen them itself.
type Settings struct {
	Endpoint           string `json:"endpoint"`
	EndpointConfigured bool   `json:"endpointConfigured"`
	APIKey             string `json:"-"`
	Model              string `json:"model"`
	MaxToolFileChars   int    `json:"maxToolFileChars"`
	MaxToolCalls       int    `json:"maxToolCalls"`
	// ContextTokens is the user's cap on the context window, 0 when unset.
	ContextTokens   int    `json:"maxContextTokens"`
	EnableThinking  bool   `json:"enableThinking"`
	ReasoningBudget int    `json:"reasoningBudget"`
	ReasoningEffort string `json:"reasoningEffort"`
	Debug           bool   `json:"debug"`
	PersistSessions bool   `json:"persistSessions"`
	CodexCommand    string `json:"codexCommand"`
	CodexModel      string `json:"codexModel"`
	// ToolCalls is "native", "text" or "auto" (native, falling back to text).
	ToolCalls    string         `json:"toolCalls"`
	MCP          map[string]any `json:"-"`
	Sandbox      map[string]any `json:"-"`
	PrivatePaths []string       `json:"privatePaths"`
}

// Defaults are the built-in settings.
func Defaults() Settings {
	return Settings{MaxToolFileChars: 12000, MaxToolCalls: 128, EnableThinking: true, ReasoningBudget: -1, ReasoningEffort: "medium",
		PersistSessions: true, CodexCommand: "codex", ToolCalls: "auto", MCP: map[string]any{}}
}

func readMap(file string) map[string]any {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return m
}

// Load resolves settings for a workspace folder.
func Load(cwd string) Settings {
	s := Defaults()
	global := readMap(Path())
	s.apply(global)
	s.apply(readMap(filepath.Join(cwd, ".hackl", "config.json")))
	if sb, ok := global["sandbox"].(map[string]any); ok {
		s.Sandbox = sb
	}
	s.PrivatePaths = ParsePrivatePaths(global["privatePaths"])
	s.applyEnv()
	return s
}

// Apply layers settings from a map, such as an editor's own settings, over s.
// Sandbox and private paths count here only when the caller vouches that
// they are the user's own and not a repository's.
func (s *Settings) Apply(m map[string]any) {
	s.apply(m)
	if sb, ok := m["sandbox"].(map[string]any); ok {
		s.Sandbox = sb
	}
	if pp, ok := m["privatePaths"]; ok {
		s.PrivatePaths = ParsePrivatePaths(pp)
	}
}

func (s *Settings) apply(m map[string]any) {
	str := func(k string, dst *string) bool {
		v, ok := m[k].(string)
		if ok && strings.TrimSpace(v) != "" {
			*dst = v
			return true
		}
		return false
	}
	num := func(k string, dst *int) bool {
		v, ok := m[k].(float64)
		if ok {
			*dst = int(v)
		}
		return ok
	}
	boolean := func(k string, dst *bool) {
		if v, ok := m[k].(bool); ok {
			*dst = v
		}
	}
	if str("endpoint", &s.Endpoint) {
		s.EndpointConfigured = true
	}
	str("apiKey", &s.APIKey)
	str("model", &s.Model)
	num("maxToolFileChars", &s.MaxToolFileChars)
	num("maxToolCalls", &s.MaxToolCalls)
	num("maxContextTokens", &s.ContextTokens)
	boolean("enableThinking", &s.EnableThinking)
	num("reasoningBudget", &s.ReasoningBudget)
	str("reasoningEffort", &s.ReasoningEffort)
	boolean("debug", &s.Debug)
	boolean("persistSessions", &s.PersistSessions)
	str("codexCommand", &s.CodexCommand)
	str("codexModel", &s.CodexModel)
	str("toolCalls", &s.ToolCalls)
	if mcp, ok := m["mcp"].(map[string]any); ok {
		for k, v := range mcp {
			s.MCP[k] = v
		}
	}
}

func (s *Settings) applyEnv() {
	env := func(k string) (string, bool) {
		v := strings.TrimSpace(os.Getenv(k))
		return v, v != ""
	}
	boolean := func(v string) (bool, bool) {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off":
			return false, true
		}
		return false, false
	}
	if v, ok := env("HACKL_ENDPOINT"); ok {
		s.Endpoint, s.EndpointConfigured = v, true
	}
	if v, ok := env("HACKL_API_KEY"); ok {
		s.APIKey = v
	}
	if v, ok := env("HACKL_MODEL"); ok {
		s.Model = v
	}
	if v, ok := env("HACKL_ENABLE_THINKING"); ok {
		if b, ok := boolean(v); ok {
			s.EnableThinking = b
		}
	}
	if v, ok := env("HACKL_DEBUG"); ok {
		if b, ok := boolean(v); ok {
			s.Debug = b
		}
	}
	for k, dst := range map[string]*int{"HACKL_REASONING_BUDGET": &s.ReasoningBudget, "HACKL_MAX_CONTEXT_TOKENS": &s.ContextTokens,
		"HACKL_MAX_TOOL_FILE_CHARS": &s.MaxToolFileChars, "HACKL_MAX_TOOL_CALLS": &s.MaxToolCalls} {
		if v, ok := env(k); ok {
			if n, err := strconv.Atoi(v); err == nil {
				*dst = n
			}
		}
	}
	if v, ok := env("HACKL_REASONING_EFFORT"); ok {
		s.ReasoningEffort = v
	}
	if v, ok := env("HACKL_CODEX_COMMAND"); ok {
		s.CodexCommand = v
	}
	if v, ok := env("HACKL_TOOL_CALLS"); ok {
		s.ToolCalls = v
	}
}
