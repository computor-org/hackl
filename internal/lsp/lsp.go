package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/engine"
	"github.com/computor-org/hackl/internal/fim"
	"github.com/computor-org/hackl/internal/jsonrpc"
)

// Settings are the autocomplete options a client may send in
// initializationOptions or workspace/didChangeConfiguration.
type Settings struct {
	Enabled           bool     `json:"enabled"`
	MultiLine         string   `json:"multiLine"`
	MaxTokens         int      `json:"maxTokens"`
	DebounceMS        int      `json:"debounceMs"`
	MaxPredictMS      int      `json:"maxPredictMs"`
	ContextFiles      int      `json:"contextFiles"`
	DisabledLanguages []string `json:"disabledLanguages"`
	// Endpoint and Model name a separate FIM server; empty uses the chat server.
	Endpoint string `json:"endpoint"`
	Model    string `json:"model"`
}

// DefaultSettings follow the common practice of completion tools.
func DefaultSettings() Settings {
	return Settings{Enabled: true, MultiLine: "auto", MaxTokens: 128, DebounceMS: 120, MaxPredictMS: 1000, ContextFiles: 3,
		DisabledLanguages: []string{"plaintext", "markdown", "scminput"}}
}

// Target resolves the server once, when the first completion needs it,
// from the configured FIM endpoint and model or the chat server. progress
// sees what starting a local server reports.
type Target func(ctx context.Context, endpoint, model string, progress func(string)) (resolvedEndpoint, resolvedModel, key string, err error)

const (
	snippetFileChars = 200_000
	referenceLines   = 30
)

// Server is one LSP connection.
type Server struct {
	conn     *jsonrpc.Conn
	docs     *store
	target   Target
	mu       sync.Mutex
	settings Settings
	client   *fim.Client
	failure  string
	failedAt time.Time
	// resolving is closed when the running resolution ends.
	resolving chan struct{}
	cache     fim.Cache
	// modelEnds records that the model ended a FIM answer by itself. Chat
	// models with FIM tokens often never do, so their blocks end early.
	modelEnds bool
	snippets  struct {
		uri  string
		list []fim.Snippet
	}
	root string
}

// Serve runs until the stream ends.
func Serve(ctx context.Context, r io.Reader, w io.Writer, target Target) error {
	s := &Server{docs: newStore(), target: target, settings: DefaultSettings()}
	s.conn = jsonrpc.New(jsonrpc.Headers(r, w), s.handle)
	s.conn.CancelMethod = "$/cancelRequest"
	return s.conn.Run(ctx)
}

func (s *Server) applySettings(raw json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var wrap struct {
		Hackl *struct {
			Autocomplete json.RawMessage `json:"autocomplete"`
		} `json:"hackl"`
		Autocomplete json.RawMessage `json:"autocomplete"`
	}
	json.Unmarshal(raw, &wrap)
	ac := wrap.Autocomplete
	if wrap.Hackl != nil && len(wrap.Hackl.Autocomplete) > 0 {
		ac = wrap.Hackl.Autocomplete
	}
	if len(ac) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.settings
	json.Unmarshal(ac, &next)
	if next.Endpoint != s.settings.Endpoint || next.Model != s.settings.Model {
		s.client, s.failure, s.modelEnds = nil, "", false
	}
	s.cache.Clear()
	s.settings = next
}

func (s *Server) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "initialize":
		var p struct {
			RootURI               string          `json:"rootUri"`
			InitializationOptions json.RawMessage `json:"initializationOptions"`
		}
		json.Unmarshal(params, &p)
		if u, err := url.Parse(p.RootURI); err == nil && u.Scheme == "file" {
			s.root = u.Path
		}
		s.applySettings(p.InitializationOptions)
		return map[string]any{
			"capabilities": map[string]any{
				"textDocumentSync":         map[string]any{"openClose": true, "change": 2, "save": map[string]any{"includeText": false}},
				"inlineCompletionProvider": map[string]any{},
			},
			"serverInfo": map[string]any{"name": "hackl"},
		}, nil
	case "shutdown":
		return nil, nil
	case "exit":
		return nil, nil
	case "workspace/didChangeConfiguration":
		var p struct {
			Settings json.RawMessage `json:"settings"`
		}
		json.Unmarshal(params, &p)
		s.applySettings(p.Settings)
	case "textDocument/didOpen":
		var p struct {
			TextDocument struct {
				URI        string `json:"uri"`
				LanguageID string `json:"languageId"`
				Version    int    `json:"version"`
				Text       string `json:"text"`
			} `json:"textDocument"`
		}
		json.Unmarshal(params, &p)
		d := p.TextDocument
		s.docs.open(d.URI, d.LanguageID, d.Version, d.Text)
	case "textDocument/didChange":
		var p struct {
			TextDocument struct {
				URI     string `json:"uri"`
				Version int    `json:"version"`
			} `json:"textDocument"`
			ContentChanges []change `json:"contentChanges"`
		}
		json.Unmarshal(params, &p)
		s.docs.change(p.TextDocument.URI, p.TextDocument.Version, p.ContentChanges)
	case "textDocument/didClose":
		var p struct {
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
		}
		json.Unmarshal(params, &p)
		s.docs.close(p.TextDocument.URI)
	case "textDocument/didSave":
		s.mu.Lock()
		s.snippets.uri = ""
		s.mu.Unlock()
	case "textDocument/inlineCompletion":
		return s.inline(ctx, params)
	case "hackl/reset":
		s.mu.Lock()
		s.client, s.failure, s.modelEnds = nil, "", false
		s.cache.Clear()
		s.mu.Unlock()
		return map[string]any{}, nil
	default:
		if strings.HasPrefix(method, "$/") {
			return nil, nil
		}
		return nil, &jsonrpc.Error{Code: jsonrpc.MethodNotFound, Message: "Method not found: " + method}
	}
	return nil, nil
}

// status tells the client what autocomplete is doing, for a status bar.
// RetryAfter is how long a failed server resolution stands before the next
// completion request tries again.
var RetryAfter = 10 * time.Second

func (s *Server) status(state, text, detail string) {
	s.conn.Notify("hackl/status", map[string]any{"state": state, "text": text, "detail": detail})
}

// ensureClient waits for the server, which one resolution finds or starts
// in the background: a keystroke cancels its request, and starting a local
// model takes minutes the first time, so a request only stops waiting.
func (s *Server) ensureClient(ctx context.Context) (*fim.Client, error) {
	s.mu.Lock()
	c, failure, failedAt := s.client, s.failure, s.failedAt
	if c != nil {
		s.mu.Unlock()
		return c, nil
	}
	// A server that was not up yet, such as one an editor starts at the same
	// time, is tried again instead of leaving autocomplete off for the session.
	if failure != "" && time.Since(failedAt) < RetryAfter {
		s.mu.Unlock()
		return nil, fmt.Errorf("%s", failure)
	}
	if s.resolving == nil {
		s.resolving = make(chan struct{})
		go s.resolve(s.resolving)
	}
	wait := s.resolving
	s.mu.Unlock()
	select {
	case <-wait:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client == nil {
		return nil, fmt.Errorf("%s", s.failure)
	}
	return s.client, nil
}

func (s *Server) resolve(done chan struct{}) {
	defer func() {
		s.mu.Lock()
		s.resolving = nil
		s.mu.Unlock()
		close(done)
	}()
	ctx := context.Background()
	detail := "Resolving the autocomplete server and FIM support..."
	s.status("resolving", "Hackl AC", detail)
	s.mu.Lock()
	want, wantModel := s.settings.Endpoint, s.settings.Model
	s.mu.Unlock()
	progress := func(line string) {
		s.status("resolving", "Hackl AC", "Starting the local model: "+strings.TrimSpace(line))
	}
	endpoint, model, key, err := s.target(ctx, want, wantModel, progress)
	if err != nil {
		s.fail(err.Error())
		return
	}
	if ok := fim.CapableByName(model); ok != nil && !*ok {
		msg := fmt.Sprintf("Autocomplete model %q is a chat-only family without FIM tokens. Set hackl.autocomplete.endpoint to a coder model.", model)
		s.fail(msg)
		return
	}
	root := fim.Root(endpoint)
	support := fim.Detect(ctx, root, model, key)
	if !support.Supported() {
		s.fail(support.Reason)
		return
	}
	s.mu.Lock()
	s.client = &fim.Client{Root: root, Endpoint: endpoint, Model: model, Key: key, Support: support}
	s.mu.Unlock()
	s.status("ready", engine.ShortLabel(model), fmt.Sprintf("Inline autocomplete is on - %s - FIM %s.", model, support.Dialect))
}

func (s *Server) fail(msg string) {
	s.mu.Lock()
	s.failure, s.failedAt = msg, time.Now()
	s.mu.Unlock()
	s.status("unavailable", "Hackl AC", msg)
}

func lastNonEmptyLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

// neighborSnippets come from other open documents of the same language,
// as Copilot's neighboring tabs do. They are recomputed only when the
// completed document changes or a file is saved, never per keystroke:
// llama.cpp places them before the prefix, so a change would discard the
// cached prompt.
func (s *Server) neighborSnippets(d document, line, limit int) []fim.Snippet {
	s.mu.Lock()
	if s.snippets.uri == d.uri {
		list := s.snippets.list
		s.mu.Unlock()
		return list
	}
	s.mu.Unlock()
	from := max(0, line-referenceLines)
	to := min(len(d.lines), line+referenceLines)
	reference := strings.Join(d.lines[from:to], "\n")
	var list []fim.Snippet
	for _, other := range s.docs.neighbors(d.uri, d.language) {
		text := strings.Join(other.lines, "\n")
		if len(text) > snippetFileChars {
			continue
		}
		name := other.uri
		if u, err := url.Parse(other.uri); err == nil {
			name = u.Path
			if s.root != "" {
				if rel, err := filepath.Rel(s.root, u.Path); err == nil && !strings.HasPrefix(rel, "..") {
					name = rel
				}
			}
		}
		if sn, ok := fim.BestSnippet(name, text, reference); ok {
			list = append(list, sn)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Score > list[j].Score })
	if len(list) > limit {
		list = list[:limit]
	}
	s.mu.Lock()
	s.snippets.uri, s.snippets.list = d.uri, list
	s.mu.Unlock()
	return list
}

func (s *Server) inline(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position position `json:"position"`
	}
	json.Unmarshal(params, &p)
	empty := map[string]any{"items": []any{}}
	s.mu.Lock()
	cfg := s.settings
	s.mu.Unlock()
	d, ok := s.docs.get(p.TextDocument.URI)
	if !cfg.Enabled || !ok || slices.Contains(cfg.DisabledLanguages, d.language) || p.Position.Line >= len(d.lines) {
		return empty, nil
	}
	line := d.lines[p.Position.Line]
	col := byteOffset(line, p.Position.Character)
	linePrefix := line[:col]
	mode := fim.ChooseMode(linePrefix, line[col:], cfg.MultiLine)
	w := fim.MakeWindow(d.lines, p.Position.Line, col)
	if mode == fim.Skip || (strings.TrimSpace(w.Prefix) == "" && strings.TrimSpace(w.Suffix) == "") {
		return empty, nil
	}
	item := func(text string) any {
		return map[string]any{"items": []any{map[string]any{"insertText": text, "range": rng{p.Position, p.Position}}}}
	}
	cacheKey := fim.CacheContext(w.Prefix, w.Suffix)
	if cached, ok := s.cache.Lookup(cacheKey, linePrefix); ok {
		return item(cached), nil
	}
	// A newer keystroke cancels this request during the pause.
	select {
	case <-ctx.Done():
		return empty, nil
	case <-time.After(time.Duration(cfg.DebounceMS) * time.Millisecond):
	}
	c, err := s.ensureClient(ctx)
	if err != nil {
		return empty, nil
	}
	var extra []fim.Snippet
	if c.Support.Dialect != fim.OpenAI && cfg.ContextFiles > 0 {
		extra = s.neighborSnippets(d, p.Position.Line, cfg.ContextFiles)
	}
	s.mu.Lock()
	patience := 2
	if s.modelEnds {
		patience = 16
	}
	s.mu.Unlock()
	shape := fim.Shape{LinePrefix: linePrefix, PreviousLine: lastNonEmptyLine(w.Prefix[:len(w.Prefix)-len(linePrefix)]), Suffix: w.Suffix, Mode: mode}
	ans, ok := c.Complete(ctx, fim.Request{Prefix: w.Prefix, Suffix: w.Suffix, MaxTokens: cfg.MaxTokens, MaxPredictMS: cfg.MaxPredictMS,
		StopAtNewline: fim.StopsAtNewline(mode, linePrefix), Extra: extra, IsFinal: func(t string) bool { return fim.IsFinal(t, shape, patience) }})
	if ctx.Err() != nil {
		return empty, nil
	}
	if !ok {
		// Resolve again later: the server may have restarted or changed model.
		s.mu.Lock()
		s.client = nil
		s.mu.Unlock()
		s.fail("The autocomplete server answers none of /infill, /completion and /v1/completions. Chat-only servers need a separate FIM server in hackl.autocomplete.endpoint.")
		return empty, nil
	}
	if ans.Ended && mode == fim.Multi {
		s.mu.Lock()
		s.modelEnds = true
		s.mu.Unlock()
	}
	text := fim.ShapeCompletion(ans.Text, shape, ans.Ended)
	if strings.TrimSpace(text) == "" {
		return empty, nil
	}
	s.cache.Remember(cacheKey, linePrefix, text)
	return item(text), nil
}
