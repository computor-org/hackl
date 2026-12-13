// Package acp serves Hackl over the Agent Client Protocol (v1): JSON-RPC on
// stdio, as Zed, JetBrains, Neovim and the VS Code client speak it.
package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/checkpoint"
	"github.com/computor-org/hackl/internal/jsonrpc"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/tools"
)

// ProtocolVersion is the ACP major version Hackl implements.
const ProtocolVersion = 1

// OpenRequest says what a session runs on.
type OpenRequest struct {
	Cwd string
	// MCP holds the client's MCP servers in the config shape.
	MCP map[string]any
	// Settings override the user's config, from an editor's own settings.
	Settings map[string]any
	// Codex selects the Codex backend; Model then names its model.
	Codex bool
	Model string
	Ask   tools.Approver
}

// Opener builds an agent app for a workspace; tests replace it.
type Opener func(ctx context.Context, r OpenRequest) (*app.App, error)

// Server is one ACP connection.
type Server struct {
	conn     *jsonrpc.Conn
	open     Opener
	mu       sync.Mutex
	sessions map[string]*session
	next     int
	// Extra answers methods beyond ACP, such as the engine controls.
	Extra   Extra
	readFS  bool
	writeFS bool
}

type session struct {
	id      string
	app     *app.App
	open    OpenRequest
	mode    prompt.Mode
	history []chat.Message
	mu      sync.Mutex
	cancel  context.CancelFunc
}

var modes = []map[string]string{
	{"id": "ask", "name": "Ask", "description": "Read files and answer; no edits."},
	{"id": "edit", "name": "Edit", "description": "Read and edit files."},
	{"id": "work", "name": "Work", "description": "Multi-step edits without commands."},
	{"id": "agent", "name": "Agent", "description": "Edits plus commands; risky ones ask first."},
}

// Extra answers a method beyond ACP; ok is false for methods it does not
// know. notify sends progress notifications.
type Extra func(ctx context.Context, method string, params json.RawMessage, notify func(method string, params any)) (result any, ok bool, err error)

// Serve runs until the stream ends.
func Serve(ctx context.Context, r io.Reader, w io.Writer, open Opener, extra Extra) error {
	s := &Server{open: open, sessions: map[string]*session{}, Extra: extra}
	s.conn = jsonrpc.New(jsonrpc.Lines(r, w), s.handle)
	s.conn.CancelMethod = "$/cancel_request"
	err := s.conn.Run(ctx)
	s.mu.Lock()
	for _, ss := range s.sessions {
		if ss.cancel != nil {
			ss.cancel()
		}
		ss.app.Close()
	}
	s.mu.Unlock()
	return err
}

func bad(msg string) error { return &jsonrpc.Error{Code: jsonrpc.InvalidParams, Message: msg} }

func (s *Server) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "initialize":
		var p struct {
			ClientCapabilities struct {
				FS struct {
					ReadTextFile  bool `json:"readTextFile"`
					WriteTextFile bool `json:"writeTextFile"`
				} `json:"fs"`
			} `json:"clientCapabilities"`
		}
		json.Unmarshal(params, &p)
		s.readFS, s.writeFS = p.ClientCapabilities.FS.ReadTextFile, p.ClientCapabilities.FS.WriteTextFile
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"agentCapabilities": map[string]any{
				"loadSession":        false,
				"promptCapabilities": map[string]any{"image": true, "audio": false, "embeddedContext": true},
				"mcpCapabilities":    map[string]any{"http": true, "sse": false},
			},
			"agentInfo":   map[string]any{"name": "hackl", "title": "Hackl", "version": app.Version},
			"authMethods": []any{},
		}, nil
	case "authenticate":
		return map[string]any{}, nil
	case "session/new":
		return s.newSession(ctx, params)
	case "session/prompt":
		return s.prompt(ctx, params)
	case "session/set_mode":
		var p struct{ SessionID, ModeID string }
		json.Unmarshal(params, &p)
		ss := s.get(p.SessionID)
		if ss == nil {
			return nil, bad("unknown session")
		}
		if prompt.ParseMode(p.ModeID) != prompt.Mode(p.ModeID) || p.ModeID == "yolo" {
			return nil, bad("unknown mode " + p.ModeID)
		}
		ss.mu.Lock()
		ss.mode = prompt.Mode(p.ModeID)
		ss.mu.Unlock()
		return map[string]any{}, nil
	case "session/cancel":
		var p struct{ SessionID string }
		json.Unmarshal(params, &p)
		if ss := s.get(p.SessionID); ss != nil {
			ss.mu.Lock()
			if ss.cancel != nil {
				ss.cancel()
			}
			ss.mu.Unlock()
		}
		return nil, nil
	case "_hackl/undo":
		var p struct{ SessionID string }
		json.Unmarshal(params, &p)
		ss := s.get(p.SessionID)
		if ss == nil {
			return nil, bad("unknown session")
		}
		msg, err := checkpoint.Undo(ss.app.Session.Root)
		if err != nil {
			return map[string]any{"ok": false, "message": err.Error()}, nil
		}
		return map[string]any{"ok": true, "message": msg}, nil
	}
	if s.Extra != nil {
		if res, ok, err := s.Extra(ctx, method, params, func(m string, p any) { s.conn.Notify(m, p) }); ok {
			return res, err
		}
	}
	return nil, &jsonrpc.Error{Code: jsonrpc.MethodNotFound, Message: "Method not found: " + method}
}

func (s *Server) get(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

// mcpServers converts the client's MCP servers to the config shape.
func mcpServers(raw []map[string]any) map[string]any {
	out := map[string]any{}
	for _, m := range raw {
		name, _ := m["name"].(string)
		if name == "" {
			continue
		}
		pairs := func(key string) map[string]any {
			res := map[string]any{}
			list, _ := m[key].([]any)
			for _, item := range list {
				kv, _ := item.(map[string]any)
				k, _ := kv["name"].(string)
				v, _ := kv["value"].(string)
				if k != "" {
					res[k] = v
				}
			}
			return res
		}
		if u, ok := m["url"].(string); ok {
			out[name] = map[string]any{"type": "remote", "url": u, "headers": pairs("headers")}
			continue
		}
		cmd, _ := m["command"].(string)
		if cmd == "" {
			continue
		}
		command := []any{cmd}
		if args, ok := m["args"].([]any); ok {
			command = append(command, args...)
		}
		out[name] = map[string]any{"type": "local", "command": command, "environment": pairs("env")}
	}
	return out
}

func (s *Server) newSession(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Cwd        string           `json:"cwd"`
		MCPServers []map[string]any `json:"mcpServers"`
		Meta       struct {
			Hackl struct {
				Settings map[string]any `json:"settings"`
				Backend  struct {
					Kind  string `json:"kind"`
					Model string `json:"model"`
				} `json:"backend"`
			} `json:"hackl"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &p) != nil || !filepath.IsAbs(p.Cwd) {
		return nil, bad("cwd must be an absolute path")
	}
	s.mu.Lock()
	s.next++
	id := fmt.Sprintf("hackl-%d-%d", os.Getpid(), s.next)
	s.mu.Unlock()
	ss := &session{id: id, mode: prompt.Agent}
	ss.open = OpenRequest{Cwd: p.Cwd, MCP: mcpServers(p.MCPServers), Settings: p.Meta.Hackl.Settings,
		Codex: p.Meta.Hackl.Backend.Kind == "codex", Model: p.Meta.Hackl.Backend.Model, Ask: s.approver(id)}
	a, err := s.openApp(ctx, id, ss.open)
	if err != nil {
		return nil, err
	}
	ss.app = a
	s.mu.Lock()
	s.sessions[id] = ss
	s.mu.Unlock()
	return map[string]any{"sessionId": id, "modes": map[string]any{"currentModeId": "agent", "availableModes": modes}}, nil
}

func (s *Server) openApp(ctx context.Context, id string, r OpenRequest) (*app.App, error) {
	a, err := s.open(ctx, r)
	if err != nil {
		return nil, err
	}
	if s.readFS && s.writeFS {
		a.Session.FS = &clientFS{s: s, session: id}
	}
	return a, nil
}

// clientFS reads and writes through the client's fs/* methods.
type clientFS struct {
	s       *Server
	session string
}

func (f *clientFS) Read(ctx context.Context, path string) (string, error) {
	var res struct {
		Content string `json:"content"`
	}
	err := f.s.conn.Call(ctx, "fs/read_text_file", map[string]any{"sessionId": f.session, "path": path}, &res)
	return res.Content, err
}

func (f *clientFS) Write(ctx context.Context, path, content string) (string, error) {
	var res struct {
		Meta struct {
			Hackl struct {
				Report string `json:"report"`
			} `json:"hackl"`
		} `json:"_meta"`
	}
	err := f.s.conn.Call(ctx, "fs/write_text_file", map[string]any{"sessionId": f.session, "path": path, "content": content}, &res)
	return res.Meta.Hackl.Report, err
}

// approver turns Hackl's approvals into session/request_permission.
func (s *Server) approver(sessionID string) tools.Approver {
	return func(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
		options := []map[string]string{{"optionId": "once", "name": r.ApproveLabel, "kind": "allow_once"}}
		if r.Prefix != "" && len(r.Scopes) > 0 {
			options[0]["name"] = "Allow once"
			options = append(options,
				map[string]string{"optionId": "session", "name": fmt.Sprintf("Allow %q for this session", r.Prefix), "kind": "allow_always"},
				map[string]string{"optionId": "always", "name": fmt.Sprintf("Always allow %q", r.Prefix), "kind": "allow_always"})
		}
		deny := r.DenyLabel
		if deny == "" {
			deny = "Deny"
		}
		options = append(options, map[string]string{"optionId": "reject", "name": deny, "kind": "reject_once"})
		title := r.Title
		if r.Detail != "" {
			title += "\n" + r.Detail
		}
		call := map[string]any{"toolCallId": agent.CallID(ctx), "title": title}
		if call["toolCallId"] == "" {
			call["toolCallId"] = "approval"
		}
		var res struct {
			Outcome struct {
				Outcome  string `json:"outcome"`
				OptionID string `json:"optionId"`
			} `json:"outcome"`
		}
		// Hackl's own clients show the request as it is instead of parsing
		// it back out of the option names.
		meta := r
		meta.Risky = r.Risky || r.Unsandboxed
		params := map[string]any{"sessionId": sessionID, "toolCall": call, "options": options, "_meta": map[string]any{"hackl": meta}}
		if err := s.conn.Call(ctx, "session/request_permission", params, &res); err != nil {
			return tools.Approval{}
		}
		if res.Outcome.Outcome != "selected" {
			return tools.Approval{}
		}
		switch res.Outcome.OptionID {
		case "once":
			return tools.Approval{Approved: true, Scope: policy.Once}
		case "session":
			return tools.Approval{Approved: true, Scope: policy.Session}
		case "always":
			return tools.Approval{Approved: true, Scope: policy.Always}
		}
		return tools.Approval{}
	}
}

func kindOf(name string) string {
	switch name {
	case tools.ReadFile, tools.ReadSkill:
		return "read"
	case tools.SearchFiles:
		return "search"
	case tools.ReplaceText, tools.CreateFile:
		return "edit"
	case tools.RunCommand:
		return "execute"
	}
	if strings.HasPrefix(name, "mcp__") {
		return "fetch"
	}
	return "other"
}

func (s *Server) update(sessionID string, u map[string]any) {
	s.conn.Notify("session/update", map[string]any{"sessionId": sessionID, "update": u})
}

// hacklPrompt is what an editor that keeps the conversation itself sends
// with a prompt: the history, its open files, basket and backend.
type hacklPrompt struct {
	Mode    string         `json:"mode"`
	History []chat.Message `json:"history"`
	Context string         `json:"context"`
	// Editor lists the open files; the binary words them for the model.
	Editor            []prompt.EditorDocument `json:"editor"`
	Targets           []prompt.Target         `json:"targets"`
	CreateAnnotations bool                    `json:"createAnnotations"`
	MaxToolCalls      int                     `json:"maxToolCalls"`
	Backend           *struct {
		Kind  string `json:"kind"`
		Model string `json:"model"`
	} `json:"backend"`
}

func (s *Server) prompt(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		SessionID string           `json:"sessionId"`
		Prompt    []map[string]any `json:"prompt"`
		Meta      struct {
			Hackl *hacklPrompt `json:"hackl"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &p) != nil {
		return nil, bad("bad prompt")
	}
	ss := s.get(p.SessionID)
	if ss == nil {
		return nil, bad("unknown session")
	}
	text, images, extra := blocks(p.Prompt, ss.app.Session.Root)
	own := p.Meta.Hackl
	var asked hacklPrompt
	if own != nil {
		asked = *own
	}
	text = prompt.TurnPrompt(text, asked.CreateAnnotations, asked.Targets)
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return nil, bad("empty prompt")
	}
	ss.mu.Lock()
	if ss.cancel != nil {
		ss.mu.Unlock()
		return nil, &jsonrpc.Error{Code: jsonrpc.InvalidRequest, Message: "a prompt is already running in this session"}
	}
	turnCtx, cancel := context.WithCancel(ctx)
	ss.cancel = cancel
	in := agent.TurnInput{Prompt: text, Context: extra, Mode: ss.mode, History: append([]chat.Message(nil), ss.history...), Images: images}
	ss.mu.Unlock()
	defer func() {
		ss.mu.Lock()
		ss.cancel = nil
		ss.mu.Unlock()
		cancel()
	}()
	if own != nil {
		if err := s.adopt(ctx, ss, own, &in); err != nil {
			return nil, err
		}
	}
	ans, err := ss.app.Session.Turn(turnCtx, in, s.forward(p.SessionID, ss.app.Session.Root))
	if turnCtx.Err() != nil && ctx.Err() == nil {
		return map[string]any{"stopReason": "cancelled"}, nil
	}
	if err != nil {
		return nil, err
	}
	if own == nil {
		ss.mu.Lock()
		ss.history = append(append(ss.history, chat.Message{Role: chat.User, Content: text}), ans.Transcript...)
		ss.history = append(ss.history, chat.Message{Role: chat.Assistant, Content: ans.Content})
		ss.mu.Unlock()
	}
	result := map[string]any{"prompt": text, "content": ans.Content, "reasoning": ans.Reasoning, "transcript": ans.Transcript, "model": ss.app.Model, "endpoint": ss.app.Endpoint}
	if ans.Annotations != nil {
		result["annotations"] = ans.Annotations
	}
	return map[string]any{"stopReason": "end_turn", "_meta": map[string]any{"hackl": result}}, nil
}

// adopt applies an editor's own conversation to the turn and switches the
// backend when the editor picked another one.
func (s *Server) adopt(ctx context.Context, ss *session, own *hacklPrompt, in *agent.TurnInput) error {
	in.History, in.Targets, in.CreateAnnotations, in.MaxToolCalls = own.History, own.Targets, own.CreateAnnotations, own.MaxToolCalls
	if own.Mode != "" {
		in.Mode = prompt.ParseMode(own.Mode)
	}
	editor := prompt.EditorContext(own.Editor, ss.app.Session.Settings.MaxFileChars)
	parts := slices.DeleteFunc([]string{editor, strings.TrimSpace(own.Context), in.Context}, func(s string) bool { return s == "" })
	in.Context = strings.Join(parts, "\n\n")
	b := own.Backend
	if b == nil || ((b.Kind == "codex") == ss.open.Codex && b.Model == ss.open.Model) {
		return nil
	}
	next := ss.open
	next.Codex, next.Model = b.Kind == "codex", b.Model
	a, err := s.openApp(ctx, ss.id, next)
	if err != nil {
		return err
	}
	ss.mu.Lock()
	ss.app.Close()
	ss.app, ss.open = a, next
	ss.mu.Unlock()
	return nil
}

// forward turns agent events into session/update notifications.
func (s *Server) forward(sessionID, root string) func(agent.Event) {
	return func(e agent.Event) {
		switch e.Type {
		case agent.EvPhase, agent.EvTokenBudget, agent.EvUsage:
			s.conn.Notify("_hackl/event", map[string]any{"sessionId": sessionID, "event": e})
		case agent.EvDelta:
			kind := "agent_message_chunk"
			if e.Channel == "reasoning" {
				kind = "agent_thought_chunk"
			}
			s.update(sessionID, map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": e.Text}})
		case agent.EvToolCall:
			u := map[string]any{"sessionUpdate": "tool_call", "toolCallId": e.ID, "title": strings.TrimSpace(e.Name + " " + e.Args),
				"name": e.Name, "kind": kindOf(e.Name), "status": "in_progress", "rawInput": e.Input}
			if p, ok := e.Input["path"].(string); ok && p != "" {
				if !filepath.IsAbs(p) {
					p = filepath.Join(root, p)
				}
				u["locations"] = []any{map[string]any{"path": p}}
			}
			s.update(sessionID, u)
		case agent.EvToolResult:
			status := "completed"
			if !e.OK {
				status = "failed"
			}
			s.update(sessionID, map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": e.ID, "status": status,
				"content": []any{map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": e.Output}}}})
		}
	}
}

// blocks turns prompt content into text, images and editor context.
func blocks(content []map[string]any, root string) (text string, images []string, ctx string) {
	var parts, extra []string
	for _, b := range content {
		switch b["type"] {
		case "text":
			if t, ok := b["text"].(string); ok {
				parts = append(parts, t)
			}
		case "image":
			mime, _ := b["mimeType"].(string)
			data, _ := b["data"].(string)
			if strings.HasPrefix(mime, "image/") && data != "" {
				if _, err := base64.StdEncoding.DecodeString(data); err == nil {
					images = append(images, "data:"+mime+";base64,"+data)
				}
			}
		case "resource_link":
			uri, _ := b["uri"].(string)
			extra = append(extra, "referenced: "+displayPath(uri, root))
		case "resource":
			r, _ := b["resource"].(map[string]any)
			uri, _ := r["uri"].(string)
			if t, ok := r["text"].(string); ok {
				extra = append(extra, fmt.Sprintf("attached %s:\n```\n%s\n```", displayPath(uri, root), t))
			}
		}
	}
	return strings.Join(parts, "\n"), images, strings.Join(extra, "\n\n")
}

func displayPath(uri, root string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	p := u.Path
	// file:///C:/x is the Windows path C:/x.
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}
