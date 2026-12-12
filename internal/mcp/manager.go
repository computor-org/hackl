package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/tools"
)

// ToolInfo is a server tool as the model sees it.
type ToolInfo struct {
	// Name is qualified: mcp__<server>__<tool>.
	Name, Server, Tool, Description string
	Schema                          map[string]any
}

// Status describes a server for the frontends.
type Status struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	ToolCount int    `json:"toolCount"`
	Error     string `json:"error,omitempty"`
}

// Manager holds the connected servers.
type Manager struct {
	mu      sync.Mutex
	clients map[string]*Client
	tools   []ToolInfo
	routes  map[string]ToolInfo
	status  []Status
}

// NewManager has no servers yet.
func NewManager() *Manager {
	return &Manager{clients: map[string]*Client{}, routes: map[string]ToolInfo{}}
}

// ConnectAll connects every enabled server concurrently; failures are kept
// in Status.
func (m *Manager) ConnectAll(ctx context.Context, servers map[string]ServerConfig, version string) {
	var wg sync.WaitGroup
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	type outcome struct {
		client *Client
		tools  []Tool
		status Status
	}
	results := make([]outcome, len(names))
	for i, name := range names {
		s := servers[name]
		if s.Enabled != nil && !*s.Enabled {
			results[i] = outcome{status: Status{Name: name, State: "disabled"}}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Connect(ctx, s, version)
			if err != nil {
				results[i] = outcome{status: Status{Name: name, State: "failed", Error: err.Error()}}
				return
			}
			list, err := c.ListTools(ctx)
			if err != nil {
				c.Close()
				results[i] = outcome{status: Status{Name: name, State: "failed", Error: err.Error()}}
				return
			}
			results[i] = outcome{client: c, tools: list, status: Status{Name: name, State: "connected", ToolCount: len(list)}}
		}()
	}
	wg.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, name := range names {
		o := results[i]
		m.status = append(m.status, o.status)
		if o.client == nil {
			continue
		}
		m.clients[name] = o.client
		for _, t := range o.tools {
			info := ToolInfo{Name: "mcp__" + name + "__" + t.Name, Server: name, Tool: t.Name, Description: strings.TrimSpace(t.Description), Schema: t.InputSchema}
			m.tools = append(m.tools, info)
			m.routes[info.Name] = info
		}
	}
}

// Tools lists every tool of every server.
func (m *Manager) Tools() []ToolInfo {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]ToolInfo(nil), m.tools...)
}

// Has reports a qualified tool name.
func (m *Manager) Has(name string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.routes[name]
	return ok
}

// Status lists the servers.
func (m *Manager) Status() []Status {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Status(nil), m.status...)
}

// Call runs a qualified tool.
func (m *Manager) Call(ctx context.Context, name string, args map[string]any) tools.Result {
	m.mu.Lock()
	route, ok := m.routes[name]
	client := m.clients[route.Server]
	m.mu.Unlock()
	if !ok {
		return tools.Fail("Unknown MCP tool: %s.", name)
	}
	if client == nil {
		return tools.Fail("MCP server %s is not connected.", route.Server)
	}
	r, err := client.CallTool(ctx, route.Tool, args)
	if err != nil {
		return tools.Fail("MCP call failed: %s", err)
	}
	return r
}

// Close disconnects every server.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clients := m.clients
	m.clients, m.routes, m.tools = map[string]*Client{}, map[string]ToolInfo{}, nil
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range clients {
		wg.Add(1)
		go func() { defer wg.Done(); c.Close() }()
	}
	wg.Wait()
}

// Specs are the tools as native tool schemas.
func (m *Manager) Specs() []chat.ToolSpec {
	var out []chat.ToolSpec
	for _, t := range m.Tools() {
		schema := t.Schema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, chat.ToolSpec{Name: t.Name, Description: firstLine(t.Description), Parameters: schema})
	}
	return out
}

// Catalog lists the tools for the text protocol's system prompt.
func (m *Manager) Catalog() string {
	ts := m.Tools()
	if len(ts) == 0 {
		return ""
	}
	lines := []string{"Extra tools (MCP). Call exactly like built-ins, parameters as top-level JSON keys:"}
	for _, t := range ts {
		desc := ""
		if t.Description != "" {
			desc = " " + firstLine(t.Description)
		}
		lines = append(lines, fmt.Sprintf(`HACKL_TOOL {"name":"%s", ...}  params: %s.%s`, t.Name, describeSchema(t.Schema), desc))
	}
	return strings.Join(append(lines, "Wait for HACKL_TOOL_RESULT before continuing."), "\n")
}

func firstLine(s string) string {
	line := strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	if len(line) > 160 {
		return line[:160] + "..."
	}
	return line
}

func describeSchema(schema map[string]any) string {
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return "no parameters"
	}
	required := map[string]bool{}
	if r, ok := schema["required"].([]any); ok {
		for _, x := range r {
			if s, ok := x.(string); ok {
				required[s] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		typ := "any"
		if p, ok := props[k].(map[string]any); ok {
			if t, ok := p["type"].(string); ok {
				typ = t
			}
		}
		flag := "?"
		if required[k] {
			flag = ""
		}
		parts = append(parts, k+flag+": "+typ)
	}
	return strings.Join(parts, ", ")
}
