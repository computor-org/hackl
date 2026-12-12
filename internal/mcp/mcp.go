// Package mcp is a minimal Model Context Protocol client: JSON-RPC 2.0 over
// stdio or Streamable HTTP. Hackl only lists and calls tools.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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
