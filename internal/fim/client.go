package fim

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Dialect is a model family's FIM markup.
type Dialect string

const (
	Qwen      Dialect = "qwen"
	CodeGemma Dialect = "codegemma"
	CodeLlama Dialect = "codellama"
	// OpenAI is /v1/completions with a suffix field, no markup known.
	OpenAI Dialect = "openai-completions"
)

// Support is how to prompt a model, or why not.
type Support struct {
	Dialect Dialect
	Stop    []string
	Reason  string
}

// Supported reports usable FIM.
func (s Support) Supported() bool { return s.Dialect != "" }

func (s Support) template(prefix, suffix string) string {
	if s.Dialect == CodeLlama {
		return "<PRE> " + prefix + " <SUF>" + suffix + " <MID>"
	}
	return "<|fim_prefix|>" + prefix + "<|fim_suffix|>" + suffix + "<|fim_middle|>"
}

var (
	qwen      = Support{Dialect: Qwen, Stop: []string{"<|fim_pad|>", "<|endoftext|>", "<|im_end|>", "<|file_sep|>", "<|fim_prefix|>", "<|fim_suffix|>", "<|fim_middle|>"}}
	codegemma = Support{Dialect: CodeGemma, Stop: []string{"<|file_separator|>", "<eos>", "<end_of_turn>", "<|fim_prefix|>", "<|fim_suffix|>", "<|fim_middle|>"}}
	codellama = Support{Dialect: CodeLlama, Stop: []string{"<EOT>", "<PRE>", "<SUF>", "<MID>"}}
	openai    = Support{Dialect: OpenAI}
)

// Model families with infill tokens, so the chat model also drives
// autocomplete. The whole Qwen line carries <|fim_prefix|>.
var capable = []string{"qwen", "codeqwen", "codellama", "code-llama", "codegemma", "code-gemma", "deepseek-coder", "deepseek_coder", "codestral", "starcoder", "stable-code", "granite-code"}

// CapableByName: true or false for known families, nil when unknown. A
// plain Gemma chats but has no infill tokens.
func CapableByName(model string) *bool {
	name := strings.ToLower(strings.TrimSpace(model))
	if name == "" {
		return nil
	}
	yes, no := true, false
	for _, h := range capable {
		if strings.Contains(name, h) {
			return &yes
		}
	}
	if strings.Contains(name, "gemma") {
		return &no
	}
	return nil
}

func byName(model string) (Support, bool) {
	name := strings.ToLower(model)
	switch {
	case strings.Contains(name, "qwen"):
		return qwen, true
	case strings.Contains(name, "codegemma"), strings.Contains(name, "code-gemma"):
		return codegemma, true
	case strings.Contains(name, "codellama"), strings.Contains(name, "code-llama"):
		return codellama, true
	}
	return Support{}, false
}

// Root is the server root without /v1.
func Root(endpoint string) string {
	return strings.TrimSuffix(strings.TrimRight(endpoint, "/"), "/v1")
}

// Detect finds the dialect from the model name or llama.cpp's /tokenize.
func Detect(ctx context.Context, root, model, key string) Support {
	if model == "" {
		model = listedModel(ctx, root, key)
	}
	if s, ok := byName(model); ok {
		return s
	}
	tokens := func(content string) int {
		ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		defer cancel()
		body, _ := json.Marshal(map[string]any{"content": content, "add_special": false, "model": model})
		req, _ := http.NewRequestWithContext(ctx, "POST", root+"/tokenize", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return -1
		}
		defer resp.Body.Close()
		var p struct {
			Tokens []any `json:"tokens"`
		}
		if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&p) != nil || p.Tokens == nil {
			return -1
		}
		return len(p.Tokens)
	}
	switch tokens("<|fim_prefix|>") {
	case -1:
		// No /tokenize: not llama.cpp, but it may offer /v1/completions.
		return openai
	case 1:
		if tokens("<|file_separator|>") == 1 {
			return codegemma
		}
		return qwen
	}
	if tokens("<PRE>") == 1 {
		return codellama
	}
	return Support{Reason: "The loaded model does not expose a supported FIM token dialect."}
}

// Request is one completion.
type Request struct {
	Prefix, Suffix string
	MaxTokens      int
	StopAtNewline  bool
	Extra          []Snippet
	// IsFinal stops the stream as soon as it returns true.
	IsFinal      func(string) bool
	MaxPredictMS int
}

// Client completes against one server.
type Client struct {
	Root, Endpoint, Model, Key string
	Support                    Support
	mu                         sync.Mutex
	route                      string
}

// Answer is a completion and whether the model ended it itself.
type Answer struct {
	Text  string
	Ended bool
}

// Complete returns false when no route answered. Routes are tried in order
// once and the working one is kept, so a keystroke costs one request.
func (c *Client) Complete(ctx context.Context, r Request) (Answer, bool) {
	stops := append(append([]string(nil), c.Support.Stop...), "\n\n\n")
	if r.StopAtNewline {
		stops = append(append([]string(nil), c.Support.Stop...), "\n")
	}
	if r.MaxPredictMS == 0 {
		r.MaxPredictMS = 1000
	}
	base := map[string]any{"n_predict": r.MaxTokens, "temperature": 0.15, "top_p": 0.9, "top_k": 40, "cache_prompt": true, "stop": stops, "t_max_predict_ms": r.MaxPredictMS}
	if c.Model != "" {
		base["model"] = c.Model
	}
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	openaiBody := func(prompt string, s []string) map[string]any {
		// The OpenAI API takes at most four stop strings, and servers that
		// follow it (Splash) refuse more. The end tokens come first.
		b := map[string]any{"prompt": prompt, "max_tokens": r.MaxTokens, "temperature": 0.15, "stop": s[:min(len(s), 4)]}
		if c.Model != "" {
			b["model"] = c.Model
		}
		return b
	}
	completions := strings.TrimRight(c.Endpoint, "/")
	if !strings.HasSuffix(completions, "/v1") {
		completions += "/v1"
	}
	completions += "/completions"
	if c.Support.Dialect == OpenAI {
		b := openaiBody(r.Prefix, stops)
		b["suffix"] = r.Suffix
		a, ok := c.post(ctx, completions, b, r, true)
		if !ok {
			return Answer{}, false
		}
		return Answer{finalise(a.Text, r.Suffix, stops), a.Ended}, true
	}
	routes := map[string]func() (Answer, bool){
		"infill": func() (Answer, bool) {
			b := with(map[string]any{"input_prefix": r.Prefix, "input_suffix": r.Suffix, "prompt": ""})
			if len(r.Extra) > 0 {
				b["input_extra"] = r.Extra
			}
			return c.post(ctx, c.Root+"/infill", b, r, false)
		},
		"completion": func() (Answer, bool) {
			return c.post(ctx, c.Root+"/completion", with(map[string]any{"prompt": c.Support.template(r.Prefix, r.Suffix)}), r, false)
		},
		// LM Studio, oMLX and other OpenAI-style servers pass FIM markers
		// through as special tokens in a raw text completion. A bare newline
		// stop ended oMLX at once before 0.8.5, so lines are cut here.
		"v1-completions": func() (Answer, bool) {
			return c.post(ctx, completions, openaiBody(c.Support.template(r.Prefix, r.Suffix), c.Support.Stop), r, true)
		},
	}
	c.mu.Lock()
	order := []string{"infill", "completion", "v1-completions"}
	if c.route != "" {
		order = []string{c.route}
	}
	c.mu.Unlock()
	for _, name := range order {
		if a, ok := routes[name](); ok {
			c.mu.Lock()
			c.route = name
			c.mu.Unlock()
			return Answer{finalise(a.Text, r.Suffix, stops), a.Ended}, true
		}
		if ctx.Err() != nil {
			return Answer{}, false
		}
	}
	// A remembered route that stopped answering is probed afresh next time.
	c.mu.Lock()
	c.route = ""
	c.mu.Unlock()
	return Answer{}, false
}

type piece struct {
	text       string
	ended, eof bool
	ok         bool
}

func parsePiece(data []byte, openaiShape bool) piece {
	if openaiShape {
		var p struct {
			Choices []struct {
				Text         *string `json:"text"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
		}
		if json.Unmarshal(data, &p) != nil || len(p.Choices) == 0 || p.Choices[0].Text == nil {
			return piece{}
		}
		ch := p.Choices[0]
		return piece{text: *ch.Text, ok: true, ended: ch.FinishReason != nil && *ch.FinishReason == "stop", eof: ch.FinishReason != nil}
	}
	var p struct {
		Content  *string `json:"content"`
		Stop     bool    `json:"stop"`
		StopType string  `json:"stop_type"`
	}
	if json.Unmarshal(data, &p) != nil || p.Content == nil {
		return piece{}
	}
	return piece{text: *p.Content, ok: true, ended: p.StopType == "eos" || p.StopType == "word", eof: p.Stop}
}

// post streams when IsFinal is set; closing the stream early also stops
// llama.cpp generating, which frees its slot.
func (c *Client) post(ctx context.Context, url string, body map[string]any, r Request, openaiShape bool) (Answer, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	body["stream"] = r.IsFinal != nil
	data, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return Answer{}, false
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Answer{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return Answer{}, false
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		var raw json.RawMessage
		if json.NewDecoder(resp.Body).Decode(&raw) != nil {
			return Answer{}, false
		}
		p := parsePiece(raw, openaiShape)
		return Answer{p.text, p.ended}, p.ok
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var text strings.Builder
	for sc.Scan() {
		line, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		line = strings.TrimSpace(line)
		if line == "[DONE]" {
			break
		}
		p := parsePiece([]byte(line), openaiShape)
		text.WriteString(p.text)
		if p.eof {
			return Answer{text.String(), p.ended}, true
		}
		if r.IsFinal != nil && r.IsFinal(text.String()) {
			return Answer{text.String(), false}, true
		}
	}
	if ctx.Err() != nil {
		return Answer{}, false
	}
	return Answer{text.String(), false}, true
}

func finalise(content, suffix string, stops []string) string {
	cut := len(content)
	for _, s := range stops {
		if s == "" {
			continue
		}
		if i := strings.Index(content, s); i >= 0 && i < cut {
			cut = i
		}
	}
	content = content[:cut]
	if lead := suffix[:min(32, len(suffix))]; lead != "" && strings.HasSuffix(content, lead) {
		content = content[:len(content)-len(lead)]
	}
	return content
}

// listedModel is the first model the server lists, for a target found
// without a model name: the name decides the FIM dialect.
func listedModel(ctx context.Context, root, key string) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", root+"/v1/models", nil)
	if err != nil {
		return ""
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var p struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&p) != nil || len(p.Data) == 0 {
		return ""
	}
	return p.Data[0].ID
}
