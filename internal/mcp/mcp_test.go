package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The test binary doubles as a stdio MCP server when this variable is set.
func TestMain(m *testing.M) {
	if os.Getenv("HACKL_FAKE_MCP") == "1" {
		fakeServer()
		return
	}
	os.Exit(m.Run())
}

func fakeServer() {
	fmt.Println("a log line on stdout")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m map[string]any
		json.Unmarshal(in.Bytes(), &m)
		id, hasID := m["id"]
		if !hasID {
			continue
		}
		var result any
		switch m["method"] {
		case "initialize":
			result = map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			p, _ := m["params"].(map[string]any)
			if p["cursor"] == nil {
				result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "Echo text.\nMore.", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}, "required": []any{"text"}}}}, "nextCursor": "2"}
			} else {
				result = map[string]any{"tools": []any{map[string]any{"name": "fail"}}}
			}
		case "tools/call":
			p, _ := m["params"].(map[string]any)
			args, _ := p["arguments"].(map[string]any)
			if p["name"] == "fail" {
				result = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "it failed"}}}
			} else {
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo " + fmt.Sprint(args["text"]) + " " + os.Getenv("HACKL_API_KEY")}}}
			}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
		fmt.Println(string(b))
	}
}

func TestStdioServerListsAndCallsToolsWithoutHacklSecrets(t *testing.T) {
	t.Setenv("HACKL_API_KEY", "SECRET")
	m := NewManager()
	defer m.Close()
	exe, _ := os.Executable()
	m.ConnectAll(context.Background(), map[string]ServerConfig{
		"fake": {Type: "local", Command: []string{exe}, Environment: map[string]string{"HACKL_FAKE_MCP": "1"}},
		"off":  {Type: "local", Command: []string{exe}, Enabled: new(bool)},
		"gone": {Type: "local", Command: []string{"/nonexistent/mcp-server"}},
	}, "test")
	if !m.Has("mcp__fake__echo") || !m.Has("mcp__fake__fail") {
		t.Fatalf("tools %+v status %+v", m.Tools(), m.Status())
	}
	r := m.Call(context.Background(), "mcp__fake__echo", map[string]any{"text": "hi"})
	if !r.OK || strings.TrimSpace(r.Content) != "echo hi" {
		t.Errorf("%+v", r)
	}
	if r := m.Call(context.Background(), "mcp__fake__fail", nil); r.OK || r.Content != "it failed" {
		t.Errorf("%+v", r)
	}
	states := map[string]string{}
	for _, s := range m.Status() {
		states[s.Name] = s.State
	}
	if states["off"] != "disabled" || states["gone"] != "failed" || states["fake"] != "connected" {
		t.Error(states)
	}
	if c := m.Catalog(); !strings.Contains(c, `"mcp__fake__echo"`) || !strings.Contains(c, "text: string. Echo text.") {
		t.Error(c)
	}
}

func TestStreamableHTTPKeepsTheSessionAndReadsEventStreams(t *testing.T) {
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			return
		}
		sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		if m["id"] == nil {
			w.WriteHeader(202)
			return
		}
		w.Header().Set("Mcp-Session-Id", "s1")
		var result any = map[string]any{}
		if m["method"] == "tools/list" {
			result = map[string]any{"tools": []any{map[string]any{"name": "search"}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": result})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
	}))
	defer srv.Close()
	c, err := Connect(context.Background(), ServerConfig{Type: "remote", URL: srv.URL}, "test")
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.ListTools(context.Background())
	if err != nil || len(list) != 1 || list[0].Name != "search" {
		t.Fatal(list, err)
	}
	c.Close()
	if sessions[0] != "" || sessions[len(sessions)-1] != "s1" {
		t.Error(sessions)
	}
}

func TestNormalizeDropsInvalidServers(t *testing.T) {
	got := Normalize(map[string]any{
		"a": map[string]any{"command": []any{"x", "y"}, "timeout": 120000.0},
		"b": map[string]any{"type": "remote", "url": "http://h/mcp", "headers": map[string]any{"A": "1"}},
		"c": map[string]any{"type": "local", "command": []any{}},
		"d": "nonsense",
	})
	if len(got) != 2 || got["a"].Type != "local" || got["a"].Timeout != 120000 || got["b"].Headers["A"] != "1" {
		t.Errorf("%+v", got)
	}
}
