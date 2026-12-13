// Package app wires settings into a ready agent session: it resolves the
// server and model, builds the backend, connects MCP servers and detects
// what the model can do. The CLI, the web server and the editor protocol
// share it.
package app

import (
	"context"
	"slices"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/codex"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/mcp"
	"github.com/computor-org/hackl/internal/sandbox"
	"github.com/computor-org/hackl/internal/tools"
)

// Version is set at build time.
var Version = "0.9.0-dev"

// Options select the backend.
type Options struct {
	Cwd      string
	Settings config.Settings
	Codex    bool
	// MCPFilter connects only the named servers.
	MCPFilter []string
	// SandboxMode overrides the configured mode.
	SandboxMode string
	Ask         tools.Approver
	Audit       func(string)
	Log         func(string)
}

// App is a connected backend plus its session.
type App struct {
	Session  *agent.Session
	Endpoint string
	Model    string
	MCP      *mcp.Manager
	// PersistSessions saves conversations for a later --resume or load.
	PersistSessions bool
}

// DefaultContextTokens is the window when neither the server nor the user
// names one: agent turns with file reads and test output need about this much.
const DefaultContextTokens = 131072

// ContextWindow is the server's window, capped by the user's setting, which
// alone counts when the server reports none.
func ContextWindow(setting, server int) int {
	switch {
	case server > 0 && (setting <= 0 || setting > server):
		return server
	case setting > 0:
		return setting
	}
	return DefaultContextTokens
}

// Open resolves the target and connects everything.
func Open(ctx context.Context, o Options) (*App, error) {
	s := o.Settings
	var backend chat.Backend
	var endpoint, model string
	native := s.ToolCalls != "text"
	remote := false
	contextTokens := ContextWindow(s.ContextTokens, 0)
	var vision *bool
	if o.Codex {
		model = s.CodexModel
		if model == "" {
			model = s.Model
		}
		if model == "" {
			if d := codex.Detect(s.CodexCommand); len(d.Models) > 0 {
				model = d.Models[0]
			}
		}
		endpoint, remote, native = "codex", true, false
		backend = &codex.Backend{Command: s.CodexCommand, Model: model, Cwd: o.Cwd, Version: Version}
	} else {
		t, err := engine.ResolveTarget(ctx, s.Endpoint, s.EndpointConfigured, s.Model, s.APIKey, nil)
		if err != nil {
			return nil, err
		}
		endpoint, model = t.Endpoint, t.Model
		cfg := chat.Config{Endpoint: endpoint, Model: model, APIKey: s.APIKey}
		thinking := s.EnableThinking && s.ReasoningEffort != "off"
		cfg.EnableThinking = &thinking
		if thinking {
			cfg.ReasoningEffort = s.ReasoningEffort
			budget := s.ReasoningBudget
			cfg.ReasoningBudget = &budget
		}
		backend = chat.New(cfg)
		remote = engine.NonLocal(endpoint)
		contextTokens = ContextWindow(s.ContextTokens, engine.ContextTokens(ctx, endpoint, model, s.APIKey))
		vision = chat.DetectVision(ctx, endpoint, model, s.APIKey)
	}
	sb := sandbox.FromEnv(sandbox.Parse(s.Sandbox, sandbox.Default))
	if o.SandboxMode != "" {
		sb.Mode = sandbox.Mode(o.SandboxMode)
	}
	var manager *mcp.Manager
	servers := mcp.Normalize(s.MCP)
	for name, srv := range servers {
		if (srv.Enabled != nil && !*srv.Enabled) || (len(o.MCPFilter) > 0 && !slices.Contains(o.MCPFilter, name)) {
			delete(servers, name)
		}
	}
	if len(servers) > 0 {
		manager = mcp.NewManager()
		manager.ConnectAll(ctx, servers, Version)
	}
	sess := &agent.Session{Backend: backend, Root: o.Cwd, MCP: manager, Ask: o.Ask, Audit: o.Audit,
		Settings: agent.Settings{MaxFileChars: s.MaxToolFileChars, MaxToolCalls: s.MaxToolCalls, ContextTokens: contextTokens, Sandbox: sb,
			Remote: remote, PrivatePaths: s.PrivatePaths, Vision: vision, Native: native}}
	return &App{Session: sess, Endpoint: endpoint, Model: model, MCP: manager, PersistSessions: s.PersistSessions}, nil
}

// Close ends the backend and the MCP servers.
func (a *App) Close() {
	a.Session.Backend.Close()
	a.MCP.Close()
}
