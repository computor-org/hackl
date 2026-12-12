// Package jsonrpc is a JSON-RPC 2.0 connection over a byte stream. The same
// code serves the MCP client, the Agent Client Protocol and LSP servers, and
// the Codex app-server client. Messages are framed as newline-delimited JSON
// or, for LSP, with Content-Length headers.
package jsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Message is any JSON-RPC message.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("error %d: %s", e.Code, e.Message) }

// Standard error codes.
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	InternalError  = -32603
	// RequestCancelled is LSP's code for a request the client cancelled.
	RequestCancelled = -32800
)

// Framing reads and writes one message at a time.
type Framing interface {
	Read() ([]byte, error)
	Write([]byte) error
}

// Lines frames messages as newline-delimited JSON.
func Lines(r io.Reader, w io.Writer) Framing {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 64*1024), 64*1024*1024)
	return &lines{s: s, w: w}
}

type lines struct {
	s  *bufio.Scanner
	w  io.Writer
	mu sync.Mutex
}

func (l *lines) Read() ([]byte, error) {
	for l.s.Scan() {
		if b := strings.TrimSpace(l.s.Text()); b != "" {
			return []byte(b), nil
		}
	}
	if err := l.s.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (l *lines) Write(b []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.w.Write(append(b, '\n'))
	return err
}

// Headers frames messages with Content-Length headers, as LSP does.
func Headers(r io.Reader, w io.Writer) Framing { return &headers{r: bufio.NewReader(r), w: w} }

type headers struct {
	r  *bufio.Reader
	w  io.Writer
	mu sync.Mutex
}

func (h *headers) Read() ([]byte, error) {
	length := -1
	for {
		line, err := h.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if length < 0 {
				continue
			}
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				return nil, fmt.Errorf("bad Content-Length %q", v)
			}
		}
	}
	buf := make([]byte, length)
	_, err := io.ReadFull(h.r, buf)
	return buf, err
}

func (h *headers) Write(b []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, err := fmt.Fprintf(h.w, "Content-Length: %d\r\n\r\n", len(b)); err != nil {
		return err
	}
	_, err := h.w.Write(b)
	return err
}

// Handler answers an incoming request; for a notification the result is
// dropped. Returning an *Error sends it as is.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// Conn is one connection. Incoming requests run concurrently, each with a
// context that ends when the peer cancels it or the connection closes.
// Notifications run in order and must not block for long.
type Conn struct {
	f       Framing
	handler Handler
	mu      sync.Mutex
	nextID  int64
	pending map[string]chan Message
	running map[string]context.CancelFunc
	closed  chan struct{}
	err     error
	// CancelMethod names the peer's cancel notification ("$/cancelRequest"
	// for LSP and MCP-style "notifications/cancelled").
	CancelMethod string
}

// New starts reading from f. handler may be nil for a pure client.
func New(f Framing, handler Handler) *Conn {
	c := &Conn{f: f, handler: handler, pending: map[string]chan Message{}, running: map[string]context.CancelFunc{}, closed: make(chan struct{})}
	return c
}

// Run reads messages until the stream ends; it returns the read error.
func (c *Conn) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var err error
	for {
		var b []byte
		if b, err = c.f.Read(); err != nil {
			break
		}
		var m Message
		if json.Unmarshal(b, &m) != nil {
			c.send(Message{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &Error{Code: ParseError, Message: "Parse error"}})
			continue
		}
		c.dispatch(ctx, m)
	}
	c.mu.Lock()
	c.err = err
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	close(c.closed)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Done is closed when Run returns.
func (c *Conn) Done() <-chan struct{} { return c.closed }

func (c *Conn) dispatch(ctx context.Context, m Message) {
	if m.Method == "" {
		c.mu.Lock()
		ch := c.pending[string(m.ID)]
		delete(c.pending, string(m.ID))
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
		return
	}
	if c.CancelMethod != "" && m.Method == c.CancelMethod {
		var p struct {
			ID        json.RawMessage `json:"id"`
			RequestID json.RawMessage `json:"requestId"`
		}
		json.Unmarshal(m.Params, &p)
		id := p.ID
		if id == nil {
			id = p.RequestID
		}
		c.mu.Lock()
		if cancel := c.running[string(id)]; cancel != nil {
			cancel()
		}
		c.mu.Unlock()
		return
	}
	if c.handler == nil {
		if m.ID != nil {
			c.send(Message{JSONRPC: "2.0", ID: m.ID, Error: &Error{Code: MethodNotFound, Message: "Method not found: " + m.Method}})
		}
		return
	}
	// Notifications run in order on the reading goroutine: streamed updates
	// must not overtake each other.
	if m.ID == nil {
		c.handler(ctx, m.Method, m.Params)
		return
	}
	reqCtx, cancel := context.WithCancel(ctx)
	if m.ID != nil {
		c.mu.Lock()
		c.running[string(m.ID)] = cancel
		c.mu.Unlock()
	}
	go func() {
		defer cancel()
		result, err := c.handler(reqCtx, m.Method, m.Params)
		if m.ID == nil {
			return
		}
		c.mu.Lock()
		delete(c.running, string(m.ID))
		c.mu.Unlock()
		reply := Message{JSONRPC: "2.0", ID: m.ID}
		var rpcErr *Error
		switch {
		case errors.As(err, &rpcErr):
			reply.Error = rpcErr
		case err != nil && reqCtx.Err() != nil && ctx.Err() == nil:
			reply.Error = &Error{Code: RequestCancelled, Message: "Request cancelled"}
		case err != nil:
			reply.Error = &Error{Code: InternalError, Message: err.Error()}
		default:
			b, merr := json.Marshal(result)
			if merr != nil {
				reply.Error = &Error{Code: InternalError, Message: merr.Error()}
			} else {
				reply.Result = b
			}
		}
		c.send(reply)
	}()
}

func (c *Conn) send(m Message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.f.Write(b)
}

// Notify sends a notification.
func (c *Conn) Notify(method string, params any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.send(Message{JSONRPC: "2.0", Method: method, Params: b})
}

// ErrClosed is returned for calls on a closed connection.
var ErrClosed = errors.New("connection closed")

// Call sends a request and decodes the result into result (which may be nil).
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	select {
	case <-c.closed:
		c.mu.Unlock()
		return ErrClosed
	default:
	}
	c.nextID++
	id := json.RawMessage(strconv.FormatInt(c.nextID, 10))
	ch := make(chan Message, 1)
	c.pending[string(id)] = ch
	c.mu.Unlock()
	if err := c.send(Message{JSONRPC: "2.0", ID: id, Method: method, Params: b}); err != nil {
		c.forget(id)
		return err
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if m.Error != nil {
			return m.Error
		}
		if result != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, result)
		}
		return nil
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *Conn) forget(id json.RawMessage) {
	c.mu.Lock()
	delete(c.pending, string(id))
	c.mu.Unlock()
}
