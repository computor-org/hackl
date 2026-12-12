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

	"github.com/computor-org/hackl/internal/jsonrpc"
)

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
