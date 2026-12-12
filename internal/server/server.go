// Package server serves the web UI on loopback: the embedded page, and one
// WebSocket per conversation that carries prompts in and turn events out.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/checkpoint"
	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/tools"
	"github.com/computor-org/hackl/web"
)

// Strict headers for every response. The CSP keeps the UI same-origin;
// 'unsafe-inline' styles are only for KaTeX's inline offsets, and markdown
// renders with html off, so model output carries no markup.
var securityHeaders = map[string]string{
	"Referrer-Policy":         "no-referrer",
	"X-Content-Type-Options":  "nosniff",
	"Content-Security-Policy": "default-src 'self'; connect-src 'self' ws: wss:; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; form-action 'none'",
}

// TokenCookie carries the credential after the bootstrap redirect.
const TokenCookie = "hackl_token"

var allModes = []string{"ask", "edit", "work", "agent", "yolo"}

// Options configure a server.
type Options struct {
	Host, Token string
	Port        int
	AllowYolo   bool
	// NewSession returns the agent session for one connection.
	NewSession func(ask tools.Approver) *agent.Session
	Endpoint   string
	Model      string
}

// Server is a running web UI.
type Server struct {
	URL, Token string
	Port       int
	srv        *http.Server
	mu         sync.Mutex
	conns      map[*Conn]bool
}

// Start listens and serves until Close.
func Start(o Options) (*Server, error) {
	host := o.Host
	if host == "" {
		host = "127.0.0.1"
	}
	token := o.Token
	if token == "" {
		b := make([]byte, 32)
		rand.Read(b)
		token = hex.EncodeToString(b)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(host, fmt.Sprint(max(o.Port, 0))))
	if err != nil {
		return nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	s := &Server{Token: token, Port: port, URL: fmt.Sprintf("http://%s/?token=%s", net.JoinHostPort(host, fmt.Sprint(port)), token), conns: map[*Conn]bool{}}
	s.srv = &http.Server{Handler: s.handler(o, token)}
	go s.srv.Serve(l)
	return s, nil
}

// Close ends every connection and the listener.
func (s *Server) Close() {
	s.mu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.srv.Close()
}

var loopback = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "[::1]": true}

// allowedHost: binding to loopback plus a Host allowlist defeats DNS
// rebinding against the local server.
func allowedHost(r *http.Request) bool {
	h := r.Host
	if strings.HasPrefix(h, "[") {
		if i := strings.Index(h, "]"); i > 0 {
			h = h[:i+1]
		}
	} else if i := strings.LastIndex(h, ":"); i >= 0 {
		h = h[:i]
	}
	return loopback[h]
}

// allowedOrigin blocks a page in the user's browser from driving the server.
func allowedOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && loopback[u.Hostname()]
}

func supplied(r *http.Request) string {
	if c, err := r.Cookie(TokenCookie); err == nil && c.Value != "" {
		return c.Value
	}
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
		return strings.TrimSpace(a[7:])
	}
	return ""
}

func equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

func (s *Server) handler(o Options, token string) http.Handler {
	assets, _ := fs.Sub(web.FS, ".")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"ok":true}`))
			return
		}
		if !allowedHost(r) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		for k, v := range securityHeaders {
			w.Header().Set(k, v)
		}
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			if !allowedOrigin(r) || !equal(supplied(r), token) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			c, err := Upgrade(w, r)
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns[c] = true
			s.mu.Unlock()
			serveConn(c, o)
			s.mu.Lock()
			delete(s.conns, c)
			s.mu.Unlock()
			return
		}
		// Bootstrap: a one-time ?token= sets an HttpOnly cookie and redirects
		// to a token-free URL, so the credential leaves the address bar.
		if q := r.URL.Query().Get("token"); q != "" && equal(q, token) {
			http.SetCookie(w, &http.Cookie{Name: TokenCookie, Value: token, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/"})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "index.html"
		}
		data, err := fs.ReadFile(assets, name)
		if err != nil {
			name = "index.html"
			data, _ = fs.ReadFile(assets, name)
		}
		ct := mime.TypeByExtension(path.Ext(name))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Write(data)
	})
}

var imageURL = regexp.MustCompile(`^data:image/(?:png|jpeg|gif|webp|bmp);base64,`)

type clientMessage struct {
	Type       string `json:"type"`
	Prompt     string `json:"prompt"`
	Mode       string `json:"mode"`
	Images     []any  `json:"images"`
	ApprovalID string `json:"approvalId"`
	Approved   bool   `json:"approved"`
	Scope      string `json:"scope"`
	Action     string `json:"action"`
	Key        string `json:"key"`
	Value      string `json:"value"`
}

// serveConn runs one conversation until the socket closes.
func serveConn(c *Conn, o Options) {
	send := func(v any) {
		b, _ := json.Marshal(v)
		c.Send(b)
	}
	var mu sync.Mutex
	var history []chat.Message
	approvals := map[string]chan tools.Approval{}
	nextID := 0
	var cancel context.CancelFunc
	rejectAll := func() {
		for id, ch := range approvals {
			ch <- tools.Approval{}
			delete(approvals, id)
		}
	}
	ask := func(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
		mu.Lock()
		nextID++
		id := fmt.Sprint(nextID)
		ch := make(chan tools.Approval, 1)
		approvals[id] = ch
		mu.Unlock()
		msg := map[string]any{"type": "approvalRequested", "id": id}
		b, _ := json.Marshal(r)
		json.Unmarshal(b, &msg)
		msg["type"], msg["id"] = "approvalRequested", id
		send(msg)
		select {
		case a := <-ch:
			return a
		case <-ctx.Done():
			return tools.Approval{}
		}
	}
	session := o.NewSession(ask)
	send(map[string]any{"type": "state", "connected": true, "endpoint": o.Endpoint, "model": o.Model, "modes": allModes, "defaultMode": "agent", "yoloAllowed": o.AllowYolo})
	m := &engine.Manager{}
	defer func() {
		mu.Lock()
		if cancel != nil {
			cancel()
		}
		rejectAll()
		mu.Unlock()
	}()
	for {
		data, err := c.Read()
		if err != nil {
			return
		}
		var msg clientMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "ready":
			mu.Lock()
			h := prompt.DisplayHistory(history)
			mu.Unlock()
			entries := make([]map[string]string, 0, len(h))
			for _, e := range h {
				entries = append(entries, map[string]string{"role": string(e.Role), "content": e.Content})
			}
			send(map[string]any{"type": "history", "entries": entries})
		case "clear":
			mu.Lock()
			if cancel != nil {
				cancel()
			}
			history = nil
			mu.Unlock()
			send(map[string]any{"type": "cleared"})
		case "cancel":
			mu.Lock()
			if cancel != nil {
				cancel()
			}
			rejectAll()
			mu.Unlock()
		case "approvalResponse":
			mu.Lock()
			if ch, ok := approvals[msg.ApprovalID]; ok {
				ch <- tools.Approval{Approved: msg.Approved, Scope: policy.ParseScope(msg.Scope)}
				delete(approvals, msg.ApprovalID)
			}
			mu.Unlock()
		case "prompt":
			p := strings.TrimSpace(msg.Prompt)
			if p == "" {
				continue
			}
			mu.Lock()
			busy := cancel != nil
			mu.Unlock()
			if busy {
				send(map[string]any{"type": "error", "message": "A turn is already running. Cancel it before sending another prompt."})
				continue
			}
			if p == "/undo" {
				text, err := checkpoint.Undo(session.Root)
				if err != nil {
					send(map[string]any{"type": "error", "message": err.Error()})
				} else {
					send(map[string]any{"type": "done", "content": text})
				}
				continue
			}
			mode := msg.Mode
			if !slices.Contains(allModes, mode) {
				mode = "ask"
			}
			if mode == "yolo" && !o.AllowYolo {
				send(map[string]any{"type": "error", "message": "Yolo mode is disabled on this server. Start it with --allow-yolo to enable running any command without approval."})
				continue
			}
			var images []string
			for _, i := range msg.Images {
				if s, ok := i.(string); ok && imageURL.MatchString(s) && len(images) < 4 {
					images = append(images, s)
				}
			}
			ctx, stop := context.WithCancel(context.Background())
			mu.Lock()
			cancel = stop
			prev := append([]chat.Message(nil), history...)
			mu.Unlock()
			go func() {
				ans, err := session.Turn(ctx, agent.TurnInput{Prompt: p, Mode: prompt.ParseMode(mode), History: prev, Images: images},
					func(e agent.Event) {
						if ctx.Err() == nil {
							send(e)
						}
					})
				mu.Lock()
				if err == nil && ctx.Err() == nil {
					history = append(append(history, chat.Message{Role: chat.User, Content: p}), ans.Transcript...)
					history = append(history, chat.Message{Role: chat.Assistant, Content: ans.Content})
				}
				cancel = nil
				rejectAll()
				mu.Unlock()
				stop()
			}()
		case "engine":
			switch msg.Action {
			case "status":
				st := map[string]any{"state": "stopped"}
				if s := engine.QuerySession(context.Background()); s != nil && s.State != "stopped" {
					state := "running-external"
					if s.State == "running-managed" {
						state = "running-managed"
					}
					model := s.Alias
					if model == "" {
						model = s.Model
					}
					st = map[string]any{"state": state, "endpoint": s.Endpoint, "model": model, "pid": s.PID}
				}
				send(map[string]any{"type": "engineState", "status": st})
			case "list":
				send(map[string]any{"type": "engineModels", "models": m.Models()})
			}
		case "engineSet":
			if msg.Key != "model" {
				send(map[string]any{"type": "engineLog", "text": "error: only the next-start model can be changed while an owner is active"})
				continue
			}
			m.SetConfig(func(c *engine.Config) { c.Model = msg.Value })
			send(map[string]any{"type": "engineModels", "models": m.Models()})
			send(map[string]any{"type": "engineLog", "text": "model " + msg.Value + " will apply after the current owner exits"})
		}
	}
}
