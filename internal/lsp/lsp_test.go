package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/jsonrpc"
)

type infill struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (f *infill) server(t *testing.T, answer string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.bodies = append(f.bodies, b)
		f.mu.Unlock()
		if r.URL.Path != "/infill" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, piece := range strings.SplitAfter(answer, "\n") {
			p, _ := json.Marshal(map[string]any{"content": piece})
			fmt.Fprintf(w, "data: %s\n\n", p)
		}
		fmt.Fprint(w, `data: {"content":"","stop":true,"stop_type":"eos"}`+"\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func client(t *testing.T, endpoint string) *jsonrpc.Conn {
	return clientFor(t, func(ctx context.Context, e, m string, _ func(string)) (string, string, string, error) {
		return endpoint + "/v1", "qwen", "", nil
	})
}

func clientFor(t *testing.T, target Target, onNotify ...func(method string, params json.RawMessage)) *jsonrpc.Conn {
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	c := jsonrpc.New(jsonrpc.Headers(ar, aw), func(ctx context.Context, m string, p json.RawMessage) (any, error) {
		for _, f := range onNotify {
			f(m, p)
		}
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); aw.Close(); bw.Close() })
	go c.Run(ctx)
	go Serve(ctx, br, bw, target)
	var init map[string]any
	if err := c.Call(ctx, "initialize", map[string]any{"rootUri": "file:///w", "initializationOptions": map[string]any{"autocomplete": map[string]any{"debounceMs": 0}}}, &init); err != nil {
		t.Fatal(err)
	}
	return c
}

func complete(t *testing.T, c *jsonrpc.Conn, uri string, line, char int) string {
	var res struct {
		Items []struct {
			InsertText string `json:"insertText"`
		} `json:"items"`
	}
	if err := c.Call(context.Background(), "textDocument/inlineCompletion", map[string]any{"textDocument": map[string]any{"uri": uri}, "position": map[string]any{"line": line, "character": char}}, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Items) == 0 {
		return ""
	}
	return res.Items[0].InsertText
}

func TestInlineCompletionShapesABlockAndSendsNeighborSnippets(t *testing.T) {
	f := &infill{}
	srv := f.server(t, "\n    return 3.14159 * r * r\n\ndef volume(r):\n    return 4\n")
	c := client(t, srv.URL)
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/geo.py", "languageId": "python", "version": 1,
		"text": "PI_CONSTANT = 3.14159\ndef circumference(radius):\n    return 2 * PI_CONSTANT * radius\n"}})
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/a.py", "languageId": "python", "version": 1, "text": "import geo\n\n"}})
	c.Notify("textDocument/didChange", map[string]any{"textDocument": map[string]any{"uri": "file:///w/a.py", "version": 2},
		"contentChanges": []any{map[string]any{"range": map[string]any{"start": map[string]any{"line": 1, "character": 0}, "end": map[string]any{"line": 1, "character": 0}}, "text": "def area(radius):"}}})
	got := complete(t, c, "file:///w/a.py", 1, 17)
	if got != "\n    return 3.14159 * r * r" {
		t.Fatalf("%q", got)
	}
	b := f.bodies[0]
	if b["input_prefix"] != "import geo\ndef area(radius):" || b["input_extra"] == nil {
		t.Errorf("%v", b)
	}
	if extra := b["input_extra"].([]any); extra[0].(map[string]any)["filename"] != "geo.py" {
		t.Errorf("%v", extra)
	}
	// Typing along the shown suggestion answers from the cache.
	c.Notify("textDocument/didChange", map[string]any{"textDocument": map[string]any{"uri": "file:///w/a.py", "version": 3},
		"contentChanges": []any{map[string]any{"text": "import geo\ndef area(radius):\n    ret\n"}}})
	if got := complete(t, c, "file:///w/a.py", 2, 7); got != "" && len(f.bodies) != 1 {
		t.Errorf("%q after %d requests", got, len(f.bodies))
	}
}

func TestNoRequestInTheMiddleOfALineOrForDisabledLanguages(t *testing.T) {
	f := &infill{}
	srv := f.server(t, "x")
	c := client(t, srv.URL)
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/a.py", "languageId": "python", "version": 1, "text": "print(value)\n"}})
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/n.md", "languageId": "markdown", "version": 1, "text": "# Notes\n"}})
	if got := complete(t, c, "file:///w/a.py", 0, 6); got != "" {
		t.Error(got)
	}
	if got := complete(t, c, "file:///w/n.md", 1, 0); got != "" {
		t.Error(got)
	}
	if len(f.bodies) != 0 {
		t.Errorf("%d requests", len(f.bodies))
	}
}

func TestUTF16PositionsMapToBytes(t *testing.T) {
	if byteOffset("aé😀b", 4) != len("aé😀") || byteOffset("abc", 9) != 3 {
		t.Error("offsets")
	}
}

// An editor and its server start together: autocomplete that found no server
// tries again instead of staying off for the session.
func TestAServerThatComesUpLaterIsUsed(t *testing.T) {
	saved := RetryAfter
	RetryAfter = 0
	t.Cleanup(func() { RetryAfter = saved })
	f := &infill{}
	srv := f.server(t, "return n\n")
	var mu sync.Mutex
	up := false
	c := clientFor(t, func(ctx context.Context, e, m string, _ func(string)) (string, string, string, error) {
		mu.Lock()
		defer mu.Unlock()
		if !up {
			return "", "", "", fmt.Errorf("no server yet")
		}
		return srv.URL + "/v1", "qwen", "", nil
	})
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/f.py", "languageId": "python", "version": 1, "text": "def f(n):\n    \n"}})
	if got := complete(t, c, "file:///w/f.py", 1, 4); got != "" {
		t.Fatalf("answer without a server: %q", got)
	}
	mu.Lock()
	up = true
	mu.Unlock()
	if got := complete(t, c, "file:///w/f.py", 1, 4); got != "return n" {
		t.Fatalf("%q", got)
	}
}

// Starting a local model takes minutes the first time; a keystroke cancels
// its completion request, but not the one start, whose progress shows.
func TestCancelledRequestsDoNotAbortTheServerStart(t *testing.T) {
	f := &infill{}
	srv := f.server(t, "return n\n")
	release := make(chan struct{})
	var mu sync.Mutex
	starts := 0
	var statuses []string
	c := clientFor(t, func(ctx context.Context, e, m string, progress func(string)) (string, string, string, error) {
		mu.Lock()
		starts++
		mu.Unlock()
		progress("Warming up · 7 of 16 steps")
		<-release
		return srv.URL + "/v1", "qwen", "", nil
	}, func(method string, p json.RawMessage) {
		if method != "hackl/status" {
			return
		}
		var s struct{ Detail string }
		json.Unmarshal(p, &s)
		mu.Lock()
		statuses = append(statuses, s.Detail)
		mu.Unlock()
	})
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/f.py", "languageId": "python", "version": 1, "text": "def f(n):\n    \n"}})
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		var res any
		c.Call(ctx, "textDocument/inlineCompletion", map[string]any{"textDocument": map[string]any{"uri": "file:///w/f.py"}, "position": map[string]any{"line": 1, "character": 4}}, &res)
		cancel()
	}
	close(release)
	if got := complete(t, c, "file:///w/f.py", 1, 4); got != "return n" {
		t.Fatalf("%q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if starts != 1 {
		t.Errorf("%d server starts", starts)
	}
	if !strings.Contains(strings.Join(statuses, "\n"), "Starting the local model: Warming up · 7 of 16 steps") {
		t.Errorf("%q", statuses)
	}
}

func TestTheReadyStatusShowsTheShortModelLabel(t *testing.T) {
	f := &infill{}
	srv := f.server(t, "return n\n")
	var mu sync.Mutex
	var texts []string
	c := clientFor(t, func(ctx context.Context, e, m string, _ func(string)) (string, string, string, error) {
		return srv.URL + "/v1", "unsloth/qwen3.8:27b@128k", "", nil
	}, func(method string, p json.RawMessage) {
		var s struct{ State, Text string }
		json.Unmarshal(p, &s)
		if method == "hackl/status" && s.State == "ready" {
			mu.Lock()
			texts = append(texts, s.Text)
			mu.Unlock()
		}
	})
	c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{"uri": "file:///w/f.py", "languageId": "python", "version": 1, "text": "def f(n):\n    \n"}})
	complete(t, c, "file:///w/f.py", 1, 4)
	mu.Lock()
	defer mu.Unlock()
	if len(texts) == 0 || texts[0] != "qwen3.8:27b" {
		t.Errorf("%q", texts)
	}
}
