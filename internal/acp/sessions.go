package acp

import (
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/sessions"
)

// sessionParams are what session/new and session/load share.
type sessionParams struct {
	SessionID  string           `json:"sessionId"`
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

func (s *Server) newSession(ctx context.Context, params json.RawMessage) (any, error) {
	var p sessionParams
	if json.Unmarshal(params, &p) != nil || !filepath.IsAbs(p.Cwd) {
		return nil, bad("cwd must be an absolute path")
	}
	ss, err := s.startSession(ctx, p, sessions.New(p.Cwd, string(prompt.Agent), ""))
	if err != nil {
		return nil, err
	}
	return map[string]any{"sessionId": ss.id, "modes": map[string]any{"currentModeId": "agent", "availableModes": modes}}, nil
}

// loadSession continues a saved conversation, such as after the editor
// restarted the binary, and replays it to the client as ACP asks.
func (s *Server) loadSession(ctx context.Context, params json.RawMessage) (any, error) {
	var p sessionParams
	if json.Unmarshal(params, &p) != nil || !filepath.IsAbs(p.Cwd) {
		return nil, bad("cwd must be an absolute path")
	}
	saved := sessions.Load(p.SessionID)
	if saved == nil || filepath.Clean(saved.Cwd) != filepath.Clean(p.Cwd) {
		return nil, bad("no saved session " + p.SessionID + " for this folder")
	}
	if s.get(saved.ID) != nil {
		return nil, bad("session " + saved.ID + " is open")
	}
	ss, err := s.startSession(ctx, p, saved)
	if err != nil {
		return nil, err
	}
	for _, m := range prompt.DisplayHistory(saved.History) {
		kind := "agent_message_chunk"
		if m.Role == chat.User {
			kind = "user_message_chunk"
		}
		s.update(ss.id, map[string]any{"sessionUpdate": kind, "content": map[string]any{"type": "text", "text": m.Content}})
	}
	return map[string]any{"modes": map[string]any{"currentModeId": string(ss.mode), "availableModes": modes}}, nil
}

func (s *Server) startSession(ctx context.Context, p sessionParams, saved *sessions.Session) (*session, error) {
	ss := &session{id: saved.ID, mode: prompt.Agent, saved: saved}
	if m := prompt.ParseMode(saved.Mode); m != prompt.Yolo {
		ss.mode = m
	}
	ss.open = OpenRequest{Cwd: p.Cwd, MCP: mcpServers(p.MCPServers), Settings: p.Meta.Hackl.Settings,
		Codex: p.Meta.Hackl.Backend.Kind == "codex", Model: p.Meta.Hackl.Backend.Model, Ask: s.approver(ss.id)}
	a, err := s.openApp(ctx, ss.id, ss.open)
	if err != nil {
		return nil, err
	}
	ss.app = a
	s.mu.Lock()
	s.sessions[ss.id] = ss
	s.mu.Unlock()
	return ss, nil
}

// record adds a finished turn to the conversation and saves it unless the
// user turned saving off.
func (ss *session) record(text string, mode prompt.Mode, transcript []chat.Message, answer string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	h := append(ss.saved.History, chat.Message{Role: chat.User, Content: text})
	h = append(append(h, transcript...), chat.Message{Role: chat.Assistant, Content: answer})
	ss.saved.History, ss.saved.Mode, ss.saved.Model = h, string(mode), ss.app.Model
	if ss.app.PersistSessions {
		ss.saved.Save()
	}
}

// history is the conversation as a chat view shows it.
func (s *Server) history(id string) (any, error) {
	ss := s.get(id)
	if ss == nil {
		return nil, bad("unknown session")
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return map[string]any{"history": prompt.DisplayHistory(ss.saved.History)}, nil
}

// closeSession ends a session's backend and MCP servers; the editor starts
// a new conversation with a new session.
func (s *Server) closeSession(id string) (any, error) {
	s.mu.Lock()
	ss := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if ss == nil {
		return nil, bad("unknown session")
	}
	ss.mu.Lock()
	if ss.cancel != nil {
		ss.cancel()
	}
	ss.mu.Unlock()
	ss.app.Close()
	return map[string]any{}, nil
}
