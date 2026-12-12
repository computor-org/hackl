// Package mcp is a minimal Model Context Protocol client: JSON-RPC 2.0 over
// stdio or Streamable HTTP. Hackl only lists and calls tools.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/jsonrpc"
	"github.com/computor-org/hackl/internal/tools"
)

// ProtocolVersion is the MCP revision Hackl speaks.
const ProtocolVersion = "2025-06-18"

const (
	defaultTimeout = 60 * time.Second
	maxResultChars = 16000
)

// ServerConfig is one entry of the "mcp" block, in opencode's shape.
type ServerConfig struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Enabled     *bool             `json:"enabled,omitempty"`
	// Timeout per request in milliseconds; slow tools such as PDF reading
	// need more than the one-minute default.
	Timeout int `json:"timeout,omitempty"`
}

// Normalize validates a loosely typed "mcp" block; invalid entries are dropped.
func Normalize(raw map[string]any) map[string]ServerConfig {
	out := map[string]ServerConfig{}
	for name, v := range raw {
		r, ok := v.(map[string]any)
		if !ok {
			continue
		}
		var s ServerConfig
		if b, ok := r["enabled"].(bool); ok {
			s.Enabled = &b
		}
		if t, ok := r["timeout"].(float64); ok {
			s.Timeout = int(t)
		}
		typ, _ := r["type"].(string)
		cmd, isList := r["command"].([]any)
		url, hasURL := r["url"].(string)
		switch {
		case typ == "local" || (typ == "" && isList):
			for _, c := range cmd {
				if str, ok := c.(string); ok {
					s.Command = append(s.Command, str)
				}
			}
			if len(s.Command) == 0 {
				continue
			}
			s.Type, s.Environment = "local", stringMap(r["environment"])
		case typ == "remote" || hasURL:
			if !hasURL {
				continue
			}
			s.Type, s.URL, s.Headers = "remote", url, stringMap(r["headers"])
		default:
			continue
		}
		out[name] = s
	}
	return out
}

func stringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := map[string]string{}
	for k, x := range m {
		s, ok := x.(string)
		if !ok {
			return nil
		}
		out[k] = s
	}
	return out
}

// LoadServers reads the "mcp" block of the global config, which every
// frontend shares.
func LoadServers() map[string]ServerConfig {
	var file struct {
		MCP map[string]any `json:"mcp"`
	}
	config.ReadJSON(config.Path(), &file)
	return Normalize(file.MCP)
}

type transport interface {
	call(ctx context.Context, method string, params, result any) error
	notify(method string, params any) error
	close() error
}

// Client is one connected server.
type Client struct {
	t       transport
	timeout time.Duration
}

// Tool is a tool a server offers.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func (c *Client) request(ctx context.Context, method string, params, result any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	err := c.t.call(ctx, method, params, result)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("MCP request %s timed out after %s", method, c.timeout)
	}
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		return fmt.Errorf("MCP error %d: %s", rpcErr.Code, rpcErr.Message)
	}
	return err
}

func connect(ctx context.Context, t transport, timeout time.Duration, version string) (*Client, error) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	c := &Client{t: t, timeout: timeout}
	err := c.request(ctx, "initialize", map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "hackl", "version": version}}, nil)
	if err == nil {
		err = t.notify("notifications/initialized", map[string]any{})
	}
	if err != nil {
		t.close()
		return nil, err
	}
	return c, nil
}

// ListTools pages through the server's tools.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var all []Tool
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := c.request(ctx, "tools/list", params, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if cursor = page.NextCursor; cursor == "" {
			return all, nil
		}
	}
}

// CallTool runs a tool and renders its result as text.
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (tools.Result, error) {
	var r map[string]any
	if err := c.request(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &r); err != nil {
		return tools.Result{}, err
	}
	isErr, _ := r["isError"].(bool)
	return tools.Result{OK: !isErr, Content: renderResult(r)}, nil
}

// Close ends the connection.
func (c *Client) Close() error { return c.t.close() }

func renderResult(r map[string]any) string {
	content, isList := r["content"].([]any)
	if sc, ok := r["structuredContent"]; ok && !isList {
		b, _ := json.Marshal(sc)
		return truncate(string(b))
	}
	if !isList {
		b, _ := json.Marshal(r)
		return truncate(string(b))
	}
	var parts []string
	for _, item := range content {
		m, _ := item.(map[string]any)
		switch m["type"] {
		case "text":
			if t, ok := m["text"].(string); ok {
				parts = append(parts, t)
				continue
			}
		case "image":
			mime, _ := m["mimeType"].(string)
			if mime == "" {
				mime = "binary"
			}
			parts = append(parts, "[image "+mime+" omitted]")
			continue
		case "resource":
			res, _ := m["resource"].(map[string]any)
			uri, _ := res["uri"].(string)
			if uri == "" {
				uri = "resource"
			}
			if t, ok := res["text"].(string); ok {
				parts = append(parts, "[resource "+uri+"]\n"+t)
			} else {
				parts = append(parts, "[resource "+uri+"]")
			}
			continue
		}
		b, _ := json.Marshal(item)
		parts = append(parts, string(b))
	}
	out := strings.TrimSpace(strings.Join(parts, "\n"))
	if out == "" {
		out = "(empty result)"
	}
	return truncate(out)
}

func truncate(s string) string {
	if len(s) <= maxResultChars {
		return s
	}
	return fmt.Sprintf("%s\n[truncated after %d characters]", s[:maxResultChars], maxResultChars)
}

// stdio runs the server as a child process.
type stdio struct {
	cmd  *exec.Cmd
	conn *jsonrpc.Conn
	in   io.WriteCloser
	mu   sync.Mutex
	// Server logs would interleave with the chat in a terminal; only their
	// end is kept, to explain a server that exits.
	stderrTail []byte
	exited     chan struct{}
	exitErr    error
}

// Hackl's own provider secrets never reach an unrelated tool server.
var secretEnv = map[string]bool{"HACKL_API_KEY": true}

func startStdio(command []string, env map[string]string) (*stdio, error) {
	cmd := exec.Command(command[0], command[1:]...)
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !secretEnv[k] {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	s := &stdio{cmd: cmd, in: in, exited: make(chan struct{})}
	go func() {
		r := bufio.NewReader(errPipe)
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			s.mu.Lock()
			s.stderrTail = append(s.stderrTail, buf[:n]...)
			if len(s.stderrTail) > 1000 {
				s.stderrTail = s.stderrTail[len(s.stderrTail)-1000:]
			}
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	// Server-to-client requests: answer ping, refuse everything else.
	s.conn = jsonrpc.New(jsonrpc.Lines(&skipNonJSON{r: out}, in), func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "ping" {
			return map[string]any{}, nil
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.MethodNotFound, Message: "Method not found: " + method}
	})
	go s.conn.Run(context.Background())
	go func() {
		err := cmd.Wait()
		s.mu.Lock()
		lines := strings.Split(strings.TrimSpace(string(s.stderrTail)), "\n")
		last := lines[len(lines)-1]
		code := -1
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		s.exitErr = fmt.Errorf("MCP server exited with code %d", code)
		if last != "" {
			s.exitErr = fmt.Errorf("MCP server exited with code %d: %s", code, last)
		}
		_ = err
		s.mu.Unlock()
		close(s.exited)
	}()
	return s, nil
}

// skipNonJSON drops lines a server logs to stdout.
type skipNonJSON struct {
	r   io.Reader
	buf bytes.Buffer
	sc  *bufio.Scanner
}

func (s *skipNonJSON) Read(p []byte) (int, error) {
	if s.sc == nil {
		s.sc = bufio.NewScanner(s.r)
		s.sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	}
	for s.buf.Len() == 0 {
		if !s.sc.Scan() {
			if err := s.sc.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		line := bytes.TrimSpace(s.sc.Bytes())
		if len(line) > 0 && line[0] == '{' {
			s.buf.Write(line)
			s.buf.WriteByte('\n')
		}
	}
	return s.buf.Read(p)
}

func (s *stdio) call(ctx context.Context, method string, params, result any) error {
	select {
	case <-s.exited:
		return s.exitErr
	default:
	}
	err := s.conn.Call(ctx, method, params, result)
	if errors.Is(err, jsonrpc.ErrClosed) {
		<-s.exited
		return s.exitErr
	}
	return err
}

func (s *stdio) notify(method string, params any) error { return s.conn.Notify(method, params) }

func (s *stdio) close() error {
	s.in.Close()
	select {
	case <-s.exited:
	case <-time.After(2 * time.Second):
		s.cmd.Process.Kill()
		<-s.exited
	}
	return nil
}

// streamable is the Streamable HTTP transport: one POST per message, the
// answer as JSON or as an event stream that ends with the response.
type streamable struct {
	url         string
	headers     map[string]string
	mu          sync.Mutex
	session     string
	initialized bool
	nextID      int
}

func (h *streamable) post(ctx context.Context, msg map[string]any) ([]jsonrpc.Message, error) {
	body, _ := json.Marshal(msg)
	req, err := http.NewRequestWithContext(ctx, "POST", h.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	h.mu.Lock()
	if h.session != "" {
		req.Header.Set("Mcp-Session-Id", h.session)
	}
	if h.initialized {
		req.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	}
	h.mu.Unlock()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode != 202 {
		return nil, fmt.Errorf("MCP HTTP %d from %s", resp.StatusCode, h.url)
	}
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		h.mu.Lock()
		h.session = s
		h.mu.Unlock()
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var out []jsonrpc.Message
	ct := resp.Header.Get("Content-Type")
	switch {
	case strings.Contains(ct, "text/event-stream"):
		for _, event := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n\n") {
			var lines []string
			for _, l := range strings.Split(event, "\n") {
				if v, ok := strings.CutPrefix(l, "data:"); ok {
					lines = append(lines, strings.TrimLeft(v, " "))
				}
			}
			var m jsonrpc.Message
			if len(lines) > 0 && json.Unmarshal([]byte(strings.Join(lines, "\n")), &m) == nil {
				out = append(out, m)
			}
		}
	case strings.Contains(ct, "application/json"):
		var many []jsonrpc.Message
		if json.Unmarshal(data, &many) == nil {
			out = many
		} else {
			var m jsonrpc.Message
			if json.Unmarshal(data, &m) == nil {
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (h *streamable) call(ctx context.Context, method string, params, result any) error {
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	h.mu.Unlock()
	msgs, err := h.post(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Method != "" || string(m.ID) != fmt.Sprint(id) {
			continue
		}
		if m.Error != nil {
			return m.Error
		}
		if result != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, result)
		}
		return nil
	}
	return fmt.Errorf("MCP server at %s sent no response to %s", h.url, method)
}

func (h *streamable) notify(method string, params any) error {
	_, err := h.post(context.Background(), map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err == nil && method == "notifications/initialized" {
		h.mu.Lock()
		h.initialized = true
		h.mu.Unlock()
	}
	return err
}

func (h *streamable) close() error {
	h.mu.Lock()
	session := h.session
	h.mu.Unlock()
	if session == "" {
		return nil
	}
	req, _ := http.NewRequest("DELETE", h.url, nil)
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Mcp-Session-Id", session)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	return nil
}

// Connect opens a server.
func Connect(ctx context.Context, s ServerConfig, version string) (*Client, error) {
	timeout := time.Duration(s.Timeout) * time.Millisecond
	if s.Type == "local" {
		t, err := startStdio(s.Command, s.Environment)
		if err != nil {
			return nil, err
		}
		return connect(ctx, t, timeout, version)
	}
	return connect(ctx, &streamable{url: s.URL, headers: s.Headers}, timeout, version)
}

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
