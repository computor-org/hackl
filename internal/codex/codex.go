// Package codex uses an installed Codex CLI as a model backend through its
// app-server, so a ChatGPT login serves Hackl too. Hackl runs the tools
// itself and uses Codex only as the model: a read-only sandbox and no
// approvals keep Codex from changing files or asking back.
package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/jsonrpc"
)

// Backend keeps one `codex app-server` child per instance. The app-server is
// conversational (threads and turns), but the agent loop is stateless, so
// each Complete starts a fresh thread with the whole history as input.
type Backend struct {
	Command, Model, Cwd, Version string

	mu     sync.Mutex
	cmd    *exec.Cmd
	conn   *jsonrpc.Conn
	stdin  io.WriteCloser
	active *turn
	done   chan struct{}
}

type turn struct {
	threadID          string
	answer, reasoning strings.Builder
	onDelta           func(chat.DeltaKind, string) error
	result            chan error
	settled           bool
	deltaErr          error
}

func (b *Backend) start(ctx context.Context) error {
	b.mu.Lock()
	if b.conn != nil {
		b.mu.Unlock()
		return nil
	}
	command := b.Command
	if command == "" {
		command = "codex"
	}
	cmd := exec.Command(command, "app-server", "--listen", "stdio://")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		b.mu.Unlock()
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		b.mu.Unlock()
		return err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		b.mu.Unlock()
		return fmt.Errorf("Could not launch %s: %w", command, err)
	}
	b.cmd, b.stdin, b.done = cmd, stdin, make(chan struct{})
	b.conn = jsonrpc.New(jsonrpc.Lines(stdout, stdin), b.handle)
	conn, done := b.conn, b.done
	b.mu.Unlock()
	go func() {
		conn.Run(context.Background())
		cmd.Wait()
		b.mu.Lock()
		if t := b.active; t != nil {
			b.finish(t, errors.New("Codex app-server exited."))
		}
		b.mu.Unlock()
		close(done)
	}()
	if err := conn.Call(ctx, "initialize", map[string]any{"clientInfo": map[string]any{"name": "hackl", "version": b.Version}}, nil); err != nil {
		b.Close()
		return err
	}
	return conn.Notify("initialized", nil)
}

// handle answers server requests and follows the active turn.
func (b *Backend) handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var p struct {
		ThreadID  string `json:"threadId"`
		Delta     string `json:"delta"`
		WillRetry bool   `json:"willRetry"`
		Message   string `json:"message"`
		Error     struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	json.Unmarshal(params, &p)
	b.mu.Lock()
	t := b.active
	if t == nil || t.settled || (p.ThreadID != "" && p.ThreadID != t.threadID) {
		b.mu.Unlock()
		if strings.Contains(method, "Approval") || strings.HasSuffix(method, "/requestApproval") || strings.Contains(method, "elicit") {
			// Unanswered it would stall the turn; Hackl never grants Codex rights.
			return nil, &jsonrpc.Error{Code: jsonrpc.MethodNotFound, Message: "Hackl does not handle " + method}
		}
		return nil, nil
	}
	var deliver func() error
	switch method {
	case "item/agentMessage/delta":
		if p.Delta != "" {
			t.answer.WriteString(p.Delta)
			if t.onDelta != nil {
				deliver = func() error { return t.onDelta(chat.Answer, p.Delta) }
			}
		}
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta":
		if p.Delta != "" {
			t.reasoning.WriteString(p.Delta)
			if t.onDelta != nil {
				deliver = func() error { return t.onDelta(chat.Reasoning, p.Delta) }
			}
		}
	case "turn/completed":
		b.finish(t, nil)
	case "error":
		// Current app-servers nest the text: { error: { message }, willRetry }.
		if !p.WillRetry {
			msg := p.Error.Message
			if msg == "" {
				msg = p.Message
			}
			if msg == "" {
				msg = "Codex error"
			}
			b.finish(t, fmt.Errorf("Codex: %s", msg))
		}
	default:
		if strings.Contains(method, "Approval") || strings.Contains(method, "elicit") {
			b.mu.Unlock()
			return nil, &jsonrpc.Error{Code: jsonrpc.MethodNotFound, Message: "Hackl does not handle " + method}
		}
	}
	b.mu.Unlock()
	if deliver != nil {
		if err := deliver(); err != nil {
			b.mu.Lock()
			t.deltaErr = err
			b.finish(t, err)
			b.mu.Unlock()
			b.conn.Notify("turn/interrupt", map[string]any{"threadId": t.threadID})
		}
	}
	return nil, nil
}

// finish runs with b.mu held.
func (b *Backend) finish(t *turn, err error) {
	if t.settled {
		return
	}
	t.settled = true
	if b.active == t {
		b.active = nil
	}
	t.result <- err
}

// Complete runs one Codex turn on the whole conversation.
func (b *Backend) Complete(ctx context.Context, msgs []chat.Message, o chat.Options) (chat.Completion, error) {
	if err := b.start(ctx); err != nil {
		return chat.Completion{}, err
	}
	params := map[string]any{"model": b.Model, "approvalPolicy": "never", "sandbox": "read-only"}
	if b.Cwd != "" {
		params["cwd"] = b.Cwd
	}
	var thread struct {
		ThreadID string `json:"threadId"`
		Thread   struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := b.conn.Call(ctx, "thread/start", params, &thread); err != nil {
		return chat.Completion{}, err
	}
	id := thread.ThreadID
	if id == "" {
		id = thread.Thread.ID
	}
	if id == "" {
		return chat.Completion{}, errors.New("Codex thread/start did not return a thread id.")
	}
	t := &turn{threadID: id, onDelta: o.OnDelta, result: make(chan error, 1)}
	b.mu.Lock()
	b.active = t
	b.mu.Unlock()
	go func() {
		if err := b.conn.Call(ctx, "turn/start", map[string]any{"threadId": id, "input": Input(msgs), "model": b.Model}, nil); err != nil {
			b.mu.Lock()
			b.finish(t, err)
			b.mu.Unlock()
		}
	}()
	var err error
	select {
	case err = <-t.result:
	case <-ctx.Done():
		b.conn.Notify("turn/interrupt", map[string]any{"threadId": id})
		b.mu.Lock()
		b.finish(t, ctx.Err())
		b.mu.Unlock()
		err = <-t.result
	}
	b.mu.Lock()
	c := chat.Completion{Content: t.answer.String(), Reasoning: t.reasoning.String(), Model: b.Model}
	b.mu.Unlock()
	return c, err
}

// Close ends the app-server.
func (b *Backend) Close() error {
	b.mu.Lock()
	cmd, stdin, done := b.cmd, b.stdin, b.done
	b.cmd, b.conn = nil, nil
	b.mu.Unlock()
	if cmd == nil {
		return nil
	}
	stdin.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cmd.Process.Kill()
		<-done
	}
	return nil
}

// Input flattens the conversation into the one text input a thread takes.
func Input(msgs []chat.Message) []map[string]any {
	var parts []string
	for _, m := range msgs {
		if m.Content == "" {
			continue
		}
		switch m.Role {
		case chat.System:
			parts = append(parts, "[system]\n"+m.Content)
		case chat.Assistant:
			parts = append(parts, "[assistant previous turn]\n"+m.Content)
		default:
			parts = append(parts, m.Content)
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n\n"))
	if text == "" {
		return []map[string]any{}
	}
	return []map[string]any{{"type": "text", "text": text}}
}

// Detection describes an installed Codex CLI.
type Detection struct {
	Available      bool           `json:"available"`
	Command        string         `json:"command"`
	Version        string         `json:"version,omitempty"`
	AuthMode       string         `json:"authMode"`
	Models         []string       `json:"models"`
	ContextWindows map[string]int `json:"modelContextWindows"`
	Error          string         `json:"error,omitempty"`
}

// DefaultModels is the fallback list when Codex cannot list its own.
var DefaultModels = []string{"gpt-5.5", "gpt-5.4", "gpt-5.4-mini", "gpt-5.3-codex", "gpt-5.3-codex-spark", "gpt-5.2"}

// Candidates lists where a bare command may live, since editors often start
// without the user's shell PATH.
func Candidates(command, home string) []string {
	c := strings.TrimSpace(command)
	if c == "" {
		c = "codex"
	}
	if strings.ContainsAny(c, `/\`) {
		return []string{c}
	}
	var out []string
	seen := map[string]bool{}
	for _, x := range []string{c, filepath.Join(home, ".npm-global", "bin", c), filepath.Join(home, ".local", "bin", c),
		filepath.Join(home, ".bun", "bin", c), filepath.Join(home, ".yarn", "bin", c), filepath.Join(home, "node_modules", ".bin", c),
		"/opt/homebrew/bin/" + c, "/usr/local/bin/" + c} {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

func run(command string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, command, args...).Output()
}

// Detect finds Codex, its login and its models.
func Detect(command string) Detection {
	home, _ := os.UserHomeDir()
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	var errs []string
	for _, c := range Candidates(command, home) {
		out, err := run(c, "--version")
		if err != nil {
			errs = append(errs, c+": "+err.Error())
			continue
		}
		version := strings.TrimSpace(string(out))
		if version == "" {
			version = "unknown"
		}
		d := Detection{Available: true, Command: c, Version: version, AuthMode: authMode(codexHome), ContextWindows: map[string]int{}}
		if raw, err := run(c, "debug", "models"); err == nil {
			var v any
			if json.Unmarshal(raw, &v) == nil {
				d.Models, d.ContextWindows = ParseCatalog(v)
			}
		}
		if len(d.Models) == 0 {
			d.Models = configModels(codexHome)
		}
		return d
	}
	if len(errs) == 0 {
		errs = []string{"codex not found"}
	}
	return Detection{Command: command, AuthMode: "none", Models: []string{}, ContextWindows: map[string]int{}, Error: strings.Join(errs, "; ")}
}

func authMode(codexHome string) string {
	var auth struct {
		AuthMode string `json:"auth_mode"`
		Key      string `json:"OPENAI_API_KEY"`
	}
	data, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil || json.Unmarshal(data, &auth) != nil {
		return "none"
	}
	switch m := strings.ToLower(auth.AuthMode); m {
	case "chatgpt", "apikey":
		return m
	}
	if auth.Key != "" {
		return "apikey"
	}
	return "none"
}

// ParseCatalog reads `codex debug models`: listed models and their usable
// context windows.
func ParseCatalog(v any) ([]string, map[string]int) {
	windows := map[string]int{}
	var models []string
	m, _ := v.(map[string]any)
	list, _ := m["models"].([]any)
	for _, raw := range list {
		e, _ := raw.(map[string]any)
		slug, _ := e["slug"].(string)
		if slug == "" || e["visibility"] != "list" {
			continue
		}
		models = append(models, slug)
		if cw, ok := e["context_window"].(float64); ok && cw > 0 {
			pct := 100.0
			if p, ok := e["effective_context_window_percent"].(float64); ok && p > 0 {
				pct = p
			}
			windows[slug] = int(cw * pct / 100)
		}
	}
	return models, windows
}

var tomlModel = regexp.MustCompile(`^model\s*=\s*"([^"\n]+)"`)

func configModels(codexHome string) []string {
	data, _ := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	out := ModelsFromTOML(string(data))
	seen := map[string]bool{}
	for _, m := range out {
		seen[m] = true
	}
	for _, m := range DefaultModels {
		if !seen[m] {
			out = append(out, m)
		}
	}
	return out
}

// ModelsFromTOML reads only the top-level model: profile models may name
// providers Hackl cannot use without the matching Codex profile.
func ModelsFromTOML(text string) []string {
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			return nil
		}
		if m := tomlModel.FindStringSubmatch(line); m != nil {
			return []string{m[1]}
		}
	}
	return nil
}
