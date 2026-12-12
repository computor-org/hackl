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
}

// Open resolves the target and connects everything.
func Open(ctx context.Context, o Options) (*App, error) {
	s := o.Settings
	var backend chat.Backend
	var endpoint, model string
	native := s.ToolCalls != "text"
	remote := false
	contextTokens := s.ContextTokens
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
		thinking := s.EnableThinking
		cfg.EnableThinking = &thinking
		if thinking {
			budget := s.ReasoningBudget
			cfg.ReasoningBudget = &budget
		}
		backend = chat.New(cfg)
		remote = engine.NonLocal(endpoint)
		// A live server context is authoritative; the setting is the fallback.
		if n := engine.ContextTokens(ctx, endpoint, model); n > 0 {
			contextTokens = n
		}
		vision = chat.DetectVision(ctx, endpoint, model)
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
		Settings: agent.Settings{MaxFileChars: s.MaxToolFileChars, ContextTokens: contextTokens, Sandbox: sb,
			Remote: remote, PrivatePaths: s.PrivatePaths, Vision: vision, Native: native}}
	return &App{Session: sess, Endpoint: endpoint, Model: model, MCP: manager}, nil
}

// Close ends the backend and the MCP servers.
func (a *App) Close() {
	a.Session.Backend.Close()
	a.MCP.Close()
}
