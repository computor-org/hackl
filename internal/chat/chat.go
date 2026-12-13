// Package chat talks to OpenAI-compatible chat completion servers: llama.cpp,
// oMLX, LM Studio, Ollama, gateways such as Slopgate, and hosted APIs.
package chat

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Role names a message's author.
type Role string

const (
	System    Role = "system"
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)

// ToolCall is a native function call in an assistant message.
type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Message is one chat message.
type Message struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
	// Images (data URLs) sent with a user or tool message.
	Images []string `json:"images,omitempty"`
	// Native calls of an assistant message, and the call a tool message answers.
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	// Reasoning of an assistant step goes back to the model, so a thinking
	// model continues its plan instead of working it out again.
	Reasoning string `json:"reasoning_content,omitempty"`
}

// ToolSpec describes a tool for native calling.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
	// MaxArguments overrides Options.MaxCallArguments for this tool when
	// positive. A tool without free text needs few characters, so a small
	// limit cuts a call that degenerated into repeated keys early.
	MaxArguments int `json:"-"`
}

// Completion is one answer.
type Completion struct {
	Content   string
	Reasoning string
	ToolCalls []ToolCall
	Model     string
	// FinishReason as the server reports it ("stop", "length", "tool_calls").
	FinishReason string
	Usage        Usage
}

// Usage counts tokens as the server reports them.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CachedTokens     int `json:"-"`
}

// DeltaKind separates the answer from hidden reasoning while streaming.
type DeltaKind int

const (
	Answer DeltaKind = iota
	Reasoning
)

// Options shape one request.
type Options struct {
	// OnDelta sees streamed text. An error from it ends the stream early; the
	// completion so far is returned with that error.
	OnDelta         func(DeltaKind, string) error
	MaxOutputTokens int
	// EnableThinking overrides the backend's setting when not nil.
	EnableThinking *bool
	Tools          []ToolSpec
	// MaxCallArguments ends the stream with ErrCallTooLong once one tool
	// call's arguments grow past it; 0 means no limit.
	MaxCallArguments int
}

// ErrCallTooLong reports a tool call cut at its argument limit.
var ErrCallTooLong = errors.New("tool call arguments too long")

// CallTooLong names the cut tool and its limit, and matches ErrCallTooLong.
type CallTooLong struct {
	Name  string
	Limit int
}

func (e *CallTooLong) Error() string {
	return fmt.Sprintf("%s call arguments past %d characters", e.Name, e.Limit)
}

func (e *CallTooLong) Is(target error) bool { return target == ErrCallTooLong }

func (o Options) argumentLimit(name string) int {
	for _, t := range o.Tools {
		if t.Name == name && t.MaxArguments > 0 {
			return t.MaxArguments
		}
	}
	return o.MaxCallArguments
}

// Backend answers chat requests.
type Backend interface {
	Complete(ctx context.Context, messages []Message, o Options) (Completion, error)
	// Close ends child processes such as Codex's app-server.
	Close() error
}

// DefaultMaxOutputTokens bounds every answer, so a loop ends instead of
// filling the context. Thinking counts toward it, and pi and OpenCode allow
// the same.
const DefaultMaxOutputTokens = 32768

// Config selects a server and model.
type Config struct {
	Endpoint       string
	Model          string
	APIKey         string
	EnableThinking *bool
	// ReasoningEffort (low, medium, high, xhigh) goes out as reasoning_effort;
	// empty leaves the model's own default.
	ReasoningEffort string
	// ReasoningBudget caps hidden reasoning; nil leaves the server's default.
	ReasoningBudget *int
	// SessionID keeps a conversation on one node of a gateway, whose prompt
	// cache still holds it; without it each request recomputes the prompt.
	SessionID string
	Client    *http.Client
}

// OpenAI is the chat completions backend.
type OpenAI struct {
	cfg      Config
	endpoint string
	// noEffort is set once the server refused reasoning_effort or its value.
	noEffort atomic.Bool
}

// New returns a backend for cfg.
func New(cfg Config) *OpenAI {
	if cfg.SessionID == "" {
		cfg.SessionID = "hackl-" + randomID()
	}
	if cfg.Client == nil {
		cfg.Client = http.DefaultClient
	}
	return &OpenAI{cfg: cfg, endpoint: NormalizeEndpoint(cfg.Endpoint)}
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Close has nothing to end.
func (b *OpenAI) Close() error { return nil }

// NormalizeEndpoint adds /v1 to a bare host and drops trailing slashes.
func NormalizeEndpoint(v string) string {
	t := strings.TrimRight(strings.TrimSpace(v), "/")
	if t == "" {
		return t
	}
	u, err := url.Parse(t)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return t
	}
	u.Fragment = ""
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1"
	} else {
		u.Path = strings.TrimRight(u.Path, "/")
	}
	return strings.TrimRight(u.String(), "/")
}

// WireMessage is the OpenAI form: a message with images becomes a list of
// content parts, and native calls become function tool_calls.
func WireMessage(m Message) map[string]any {
	out := map[string]any{"role": string(m.Role), "content": m.Content}
	if len(m.Images) > 0 {
		parts := []any{map[string]any{"type": "text", "text": m.Content}}
		for _, u := range m.Images {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": u}})
		}
		out["content"] = parts
	}
	if len(m.ToolCalls) > 0 {
		calls := make([]any, len(m.ToolCalls))
		for i, c := range m.ToolCalls {
			calls[i] = map[string]any{"id": c.ID, "type": "function", "function": map[string]any{"name": c.Name, "arguments": c.Arguments}}
		}
		out["tool_calls"] = calls
	}
	if m.ToolCallID != "" {
		out["tool_call_id"] = m.ToolCallID
	}
	if m.Reasoning != "" {
		out["reasoning_content"] = m.Reasoning
	}
	return out
}

func (b *OpenAI) body(messages []Message, o Options) map[string]any {
	wire := make([]any, len(messages))
	for i, m := range messages {
		wire[i] = WireMessage(m)
	}
	// No temperature: the server's sampler preset applies. A fixed 0.2 drove
	// Qwen into repetition loops.
	body := map[string]any{"model": b.cfg.Model, "messages": wire, "stream": o.OnDelta != nil}
	if o.OnDelta != nil {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	maxTokens := o.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = DefaultMaxOutputTokens
	}
	body["max_tokens"] = maxTokens
	thinking := b.cfg.EnableThinking
	if o.EnableThinking != nil {
		thinking = o.EnableThinking
	}
	if thinking != nil && !*thinking {
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		body["enable_thinking"] = false
	} else {
		// One switch per request: Qwen's template refuses enable_thinking
		// next to a contradicting effort.
		if e := b.cfg.ReasoningEffort; e != "" && !b.noEffort.Load() {
			body["reasoning_effort"] = e
		}
		if b.cfg.ReasoningBudget != nil && *b.cfg.ReasoningBudget >= 0 {
			// llama.cpp honours this per request unless the server was
			// started with --reasoning-budget.
			body["thinking_budget_tokens"] = *b.cfg.ReasoningBudget
		}
	}
	if len(o.Tools) > 0 {
		tools := make([]any, len(o.Tools))
		for i, t := range o.Tools {
			tools[i] = map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters}}
		}
		body["tools"] = tools
	}
	return body
}

// APIKeyHint names the three places the key lives, so one message serves the
// CLI and the editors alike.
const APIKeyHint = "Set it with --api-key or HACKL_API_KEY (in VS Code: Hackl: Set API Key)."

// Complete sends one request. A server whose template knows other effort
// levels (Qwen4 has no medium) gets the request again without the effort,
// so the model's default applies.
func (b *OpenAI) Complete(ctx context.Context, messages []Message, o Options) (Completion, error) {
	c, err := b.retrying(ctx, messages, o)
	var e *statusError
	if err != nil && errors.As(err, &e) && e.status == 400 && strings.Contains(e.server, "reasoning_effort") && b.cfg.ReasoningEffort != "" && !b.noEffort.Swap(true) {
		return b.retrying(ctx, messages, o)
	}
	return c, err
}

// RetryDelays space the attempts after a request that failed before any of
// the answer arrived: a gateway restarting or a busy server recovers within
// seconds, and ending the agent turn would lose its work.
var RetryDelays = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

func (b *OpenAI) retrying(ctx context.Context, messages []Message, o Options) (Completion, error) {
	for attempt := 0; ; attempt++ {
		c, err := b.complete(ctx, messages, o)
		if err == nil || attempt >= len(RetryDelays) || !transient(err) {
			return c, err
		}
		select {
		case <-ctx.Done():
			return c, err
		case <-time.After(RetryDelays[attempt]):
		}
	}
}

type unreachableError struct{ err error }

func (e *unreachableError) Error() string { return e.err.Error() }

func transient(err error) bool {
	var u *unreachableError
	if errors.As(err, &u) {
		return true
	}
	var s *statusError
	return errors.As(err, &s) && (s.status == 429 || s.status == 502 || s.status == 503 || s.status == 504)
}

type statusError struct {
	status int
	server string
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }

func (b *OpenAI) complete(ctx context.Context, messages []Message, o Options) (Completion, error) {
	payload, err := json.Marshal(b.body(messages, o))
	if err != nil {
		return Completion{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", b.endpoint+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return Completion{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Session-Affinity", b.cfg.SessionID)
	req.Header.Set("X-Session-ID", b.cfg.SessionID)
	if k := strings.TrimSpace(b.cfg.APIKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := b.cfg.Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Completion{}, ctx.Err()
		}
		return Completion{}, &unreachableError{fmt.Errorf("Cannot reach %s: %s. Start a server there, or choose another endpoint (--endpoint or HACKL_ENDPOINT).", b.endpoint, cause(err))}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		json.Unmarshal(data, &e)
		return Completion{}, &statusError{resp.StatusCode, e.Error.Message, requestError(b.endpoint, resp.StatusCode, e.Error.Message, strings.TrimSpace(b.cfg.APIKey) != "")}
	}
	if o.OnDelta != nil {
		return readStream(resp.Body, o.OnDelta, o.argumentLimit)
	}
	return readWhole(resp.Body)
}

func cause(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return err.Error()
}

func requestError(endpoint string, status int, server string, hasKey bool) error {
	if status == 401 || status == 403 {
		reason := "no API key set"
		if hasKey {
			reason = "the API key was rejected"
		}
		return fmt.Errorf("The endpoint %s rejected the request (HTTP %d): %s. %s", endpoint, status, reason, APIKeyHint)
	}
	if server == "" {
		server = "the request failed."
	}
	return fmt.Errorf("The endpoint %s returned HTTP %d: %s", endpoint, status, server)
}

type wireCall struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type wireUsage struct {
	PromptTokens        int `json:"prompt_tokens"`
	CompletionTokens    int `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u *wireUsage) usage() Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens, CachedTokens: u.PromptTokensDetails.CachedTokens}
}

func readWhole(r io.Reader) (Completion, error) {
	var p struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string     `json:"content"`
				ReasoningContent string     `json:"reasoning_content"`
				Reasoning        string     `json:"reasoning"`
				ToolCalls        []wireCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *wireUsage `json:"usage"`
	}
	if err := json.NewDecoder(r).Decode(&p); err != nil {
		return Completion{}, fmt.Errorf("Chat response is not JSON: %w", err)
	}
	if len(p.Choices) == 0 {
		return Completion{}, errors.New("Chat response did not contain assistant content.")
	}
	m := p.Choices[0].Message
	c := Completion{Content: m.Content, Reasoning: m.ReasoningContent, Model: p.Model, FinishReason: p.Choices[0].FinishReason, Usage: p.Usage.usage()}
	if c.Reasoning == "" {
		c.Reasoning = m.Reasoning
	}
	for i, w := range m.ToolCalls {
		c.ToolCalls = append(c.ToolCalls, ToolCall{ID: callID(w.ID, i), Name: w.Function.Name, Arguments: w.Function.Arguments})
	}
	if c.Content == "" && len(c.ToolCalls) == 0 {
		return c, errors.New("Chat response did not contain assistant content.")
	}
	return c, nil
}

func callID(id string, i int) string {
	if id != "" {
		return id
	}
	return fmt.Sprintf("call_%d", i)
}

// stream joins server-sent chunks; tool call fragments arrive by index.
type stream struct {
	c                  Completion
	content, reasoning strings.Builder
	calls              map[int]*ToolCall
	onDelta            func(DeltaKind, string) error
	argumentLimit      func(name string) int
}

func (st *stream) finish(err error) (Completion, error) {
	st.c.Content, st.c.Reasoning = st.content.String(), st.reasoning.String()
	idx := make([]int, 0, len(st.calls))
	for i := range st.calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		call := *st.calls[i]
		call.ID = callID(call.ID, i)
		st.c.ToolCalls = append(st.c.ToolCalls, call)
	}
	return st.c, err
}

type streamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content          string     `json:"content"`
			ReasoningContent string     `json:"reasoning_content"`
			Reasoning        string     `json:"reasoning"`
			ToolCalls        []wireCall `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// apply adds one event's data; an error from onDelta ends the stream.
func (st *stream) apply(data string) error {
	d := strings.TrimSpace(data)
	if d == "" || d == "[DONE]" {
		return nil
	}
	var chunk streamChunk
	if err := json.Unmarshal([]byte(d), &chunk); err != nil {
		return fmt.Errorf("Bad stream chunk: %w", err)
	}
	if chunk.Error != nil {
		return fmt.Errorf("The server ended the stream: %s", chunk.Error.Message)
	}
	if chunk.Model != "" {
		st.c.Model = chunk.Model
	}
	if chunk.Usage != nil {
		st.c.Usage = chunk.Usage.usage()
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	ch := chunk.Choices[0]
	if ch.FinishReason != "" {
		st.c.FinishReason = ch.FinishReason
	}
	for i, w := range ch.Delta.ToolCalls {
		index := i
		if w.Index != nil {
			index = *w.Index
		}
		call := st.calls[index]
		if call == nil {
			call = &ToolCall{}
			st.calls[index] = call
		}
		if w.ID != "" {
			call.ID = w.ID
		}
		call.Name += w.Function.Name
		call.Arguments += w.Function.Arguments
		if limit := st.argumentLimit(call.Name); limit > 0 && len(call.Arguments) > limit {
			return &CallTooLong{Name: call.Name, Limit: limit}
		}
	}
	if t := ch.Delta.ReasoningContent + ch.Delta.Reasoning; t != "" {
		st.reasoning.WriteString(t)
		if err := st.onDelta(Reasoning, t); err != nil {
			return err
		}
	}
	if t := ch.Delta.Content; t != "" {
		st.content.WriteString(t)
		return st.onDelta(Answer, t)
	}
	return nil
}

// readStream reads server-sent events: data lines up to a blank line form
// one event.
func readStream(r io.Reader, onDelta func(DeltaKind, string) error, argumentLimit func(name string) int) (Completion, error) {
	st := &stream{calls: map[int]*ToolCall{}, onDelta: onDelta, argumentLimit: argumentLimit}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var data strings.Builder
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			err := st.apply(data.String())
			data.Reset()
			if err != nil {
				return st.finish(err)
			}
			continue
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(v, " "))
		}
	}
	if err := st.apply(data.String()); err != nil {
		return st.finish(err)
	}
	return st.finish(scanner.Err())
}
