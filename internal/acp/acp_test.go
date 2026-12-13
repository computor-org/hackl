package acp

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/app"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/jsonrpc"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/sessions"
)

type scripted struct {
	mu       sync.Mutex
	answers  []chat.Completion
	block    chan struct{}
	requests [][]chat.Message
}

func (s *scripted) Complete(ctx context.Context, msgs []chat.Message, o chat.Options) (chat.Completion, error) {
	if s.block != nil {
		select {
		case <-s.block:
		case <-ctx.Done():
			return chat.Completion{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, msgs)
	if len(s.answers) == 0 {
		return chat.Completion{Content: "done"}, nil
	}
	c := s.answers[0]
	s.answers = s.answers[1:]
	if o.OnDelta != nil && c.Content != "" {
		o.OnDelta(chat.Answer, c.Content)
	}
	return c, nil
}

func (s *scripted) Close() error { return nil }

type client struct {
	conn    *jsonrpc.Conn
	mu      sync.Mutex
	updates []map[string]any
	answer  string
	root    string
}

func start(t *testing.T, backend chat.Backend, answer string) (*client, string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, ".git"), 0o755)
	os.WriteFile(filepath.Join(root, "a.py"), []byte("x = 1\n"), 0o644)
	open := func(ctx context.Context, r OpenRequest) (*app.App, error) {
		return &app.App{Session: &agent.Session{Backend: backend, Root: r.Cwd, Ask: r.Ask, Settings: agent.Settings{Native: true, ContextTokens: 32768}}}, nil
	}
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	c := &client{answer: answer, root: root}
	c.conn = jsonrpc.New(jsonrpc.Lines(ar, aw), func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var p map[string]any
		json.Unmarshal(params, &p)
		c.mu.Lock()
		defer c.mu.Unlock()
		switch method {
		case "session/update":
			c.updates = append(c.updates, p["update"].(map[string]any))
		case "session/request_permission":
			c.updates = append(c.updates, map[string]any{"sessionUpdate": "permission", "options": p["options"], "toolCall": p["toolCall"], "_meta": p["_meta"]})
			return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": c.answer}}, nil
		}
		return nil, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); aw.Close(); bw.Close() })
	go c.conn.Run(ctx)
	go Serve(ctx, br, bw, open, nil)
	var init map[string]any
	if err := c.conn.Call(ctx, "initialize", map[string]any{"protocolVersion": 1}, &init); err != nil || init["protocolVersion"] != float64(1) {
		t.Fatal(init, err)
	}
	var sess struct {
		SessionID string `json:"sessionId"`
		Modes     struct {
			CurrentModeID string `json:"currentModeId"`
		} `json:"modes"`
	}
	if err := c.conn.Call(ctx, "session/new", map[string]any{"cwd": root, "mcpServers": []any{}}, &sess); err != nil || sess.Modes.CurrentModeID != "agent" {
		t.Fatal(sess, err)
	}
	return c, sess.SessionID
}

func (c *client) kinds() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, u := range c.updates {
		out = append(out, u["sessionUpdate"].(string))
	}
	return out
}

func TestPromptStreamsToolCallsAndTheAnswer(t *testing.T) {
	b := &scripted{answers: []chat.Completion{
		{ToolCalls: []chat.ToolCall{{ID: "c1", Name: "replace_text", Arguments: `{"path":"a.py","old_text":"x = 1","new_text":"x = 2"}`}}},
		{Content: "Changed x."},
	}}
	c, id := start(t, b, "once")
	var res struct {
		StopReason string `json:"stopReason"`
	}
	if err := c.conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "set x to 2"}}}, &res); err != nil {
		t.Fatal(err)
	}
	if res.StopReason != "end_turn" {
		t.Error(res)
	}
	got := strings.Join(c.kinds(), ",")
	if got != "tool_call,tool_call_update,agent_message_chunk" {
		t.Fatal(got)
	}
	first := c.updates[0]
	if first["toolCallId"] != "c1" || first["kind"] != "edit" || first["locations"] == nil {
		t.Errorf("%v", first)
	}
	if c.updates[1]["status"] != "completed" {
		t.Errorf("%v", c.updates[1])
	}
}

func TestCommandsAskThroughRequestPermission(t *testing.T) {
	b := &scripted{answers: []chat.Completion{
		{ToolCalls: []chat.ToolCall{{ID: "c7", Name: "bash", Arguments: `{"command":"git branch -D topic"}`}}},
		{Content: "ok"},
	}}
	c, id := start(t, b, "reject")
	c.conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "delete the branch"}}}, nil)
	var perm map[string]any
	for _, u := range c.updates {
		if u["sessionUpdate"] == "permission" {
			perm = u
		}
	}
	if perm == nil || perm["toolCall"].(map[string]any)["toolCallId"] != "c7" || len(perm["options"].([]any)) != 4 {
		t.Fatalf("%v", perm)
	}
	request, _ := perm["_meta"].(map[string]any)["hackl"].(map[string]any)
	if request["prefix"] != "git branch" || request["approveLabel"] != "Run" || len(request["scopes"].([]any)) != 3 || request["title"] == "" {
		t.Errorf("structured request %v", request)
	}
	var failed bool
	for _, u := range c.updates {
		failed = failed || (u["sessionUpdate"] == "tool_call_update" && u["status"] == "failed")
	}
	if !failed {
		t.Error("denied command did not fail")
	}
}

func TestCancelEndsThePromptWithCancelled(t *testing.T) {
	b := &scripted{block: make(chan struct{})}
	c, id := start(t, b, "once")
	done := make(chan string, 1)
	go func() {
		var res struct {
			StopReason string `json:"stopReason"`
		}
		c.conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "hi"}}}, &res)
		done <- res.StopReason
	}()
	time.Sleep(100 * time.Millisecond)
	c.conn.Notify("session/cancel", map[string]any{"sessionId": id})
	select {
	case r := <-done:
		if r != "cancelled" {
			t.Error(r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("prompt not cancelled")
	}
}

func TestBlocksCarryTextImagesAndResources(t *testing.T) {
	text, images, extra := blocks([]map[string]any{
		{"type": "text", "text": "look"},
		{"type": "image", "mimeType": "image/png", "data": "iVBORw0KGgo="},
		{"type": "resource", "resource": map[string]any{"uri": "file:///w/src/a.go", "text": "package a"}},
		{"type": "resource_link", "uri": "file:///w/b.go"},
	}, "/w")
	if text != "look" || len(images) != 1 || !strings.Contains(extra, "attached src/a.go:\n```\npackage a") || !strings.Contains(extra, "referenced: b.go") {
		t.Error(text, images, extra)
	}
}

func TestAReviewReturnsItsValidatedAnnotations(t *testing.T) {
	answer := "One issue.\n```hackl-annotations\n[{\"uri\":\"file:///w/a.py\",\"startLine\":2,\"severity\":\"warning\",\"message\":\"x\"}," +
		"{\"uri\":\"file:///w/a.py\",\"startLine\":90,\"message\":\"outside the target\"}]\n```"
	c, id := start(t, &scripted{answers: []chat.Completion{{Content: answer}}}, "once")
	var res struct {
		Meta struct {
			Hackl struct {
				Annotations struct {
					Items []struct {
						StartLine int    `json:"startLine"`
						TargetID  string `json:"targetId"`
					} `json:"items"`
					Dropped int `json:"dropped"`
				} `json:"annotations"`
			} `json:"hackl"`
		} `json:"_meta"`
	}
	targets := []any{map[string]any{"id": "t1", "kind": "source-range", "uri": "file:///w/a.py", "startLine": 1, "endLine": 3}}
	err := c.conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "review"}},
		"_meta": map[string]any{"hackl": map[string]any{"mode": "ask", "targets": targets, "createAnnotations": true}}}, &res)
	got := res.Meta.Hackl.Annotations
	if err != nil || len(got.Items) != 1 || got.Items[0].TargetID != "t1" || got.Items[0].StartLine != 2 || got.Dropped != 1 {
		t.Errorf("%+v %v", got, err)
	}
}

func TestReviewAndEditorFilesAreWordedByTheBinary(t *testing.T) {
	b := &scripted{}
	c, id := start(t, b, "once")
	editor := []any{map[string]any{"path": "a.py", "languageId": "python", "isActive": true, "cursorLine": 1, "cursorCharacter": 2}}
	var res struct {
		Meta struct {
			Hackl struct {
				Prompt string `json:"prompt"`
			} `json:"hackl"`
		} `json:"_meta"`
	}
	err := c.conn.Call(context.Background(), "session/prompt", map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": "/review"}},
		"_meta": map[string]any{"hackl": map[string]any{"mode": "ask", "editor": editor}}}, &res)
	if err != nil || res.Meta.Hackl.Prompt != prompt.Review("") {
		t.Fatal(res, err)
	}
	user := b.requests[0][len(b.requests[0])-1].Content
	if !strings.Contains(user, "- a.py [active python] cur 1:2") || !strings.HasSuffix(user, prompt.Review("")) {
		t.Errorf("%q", user)
	}
}

func ask(t *testing.T, c *client, id, text string, meta map[string]any) {
	t.Helper()
	params := map[string]any{"sessionId": id, "prompt": []any{map[string]any{"type": "text", "text": text}}}
	if meta != nil {
		params["_meta"] = map[string]any{"hackl": meta}
	}
	if err := c.conn.Call(context.Background(), "session/prompt", params, nil); err != nil {
		t.Fatal(err)
	}
}

func TestTheSessionKeepsTheConversationForAHacklEditor(t *testing.T) {
	b := &scripted{answers: []chat.Completion{{Content: "one"}, {Content: "two"}}}
	c, id := start(t, b, "once")
	ask(t, c, id, "first", map[string]any{"mode": "ask"})
	ask(t, c, id, "second", map[string]any{"mode": "ask"})
	var contents []string
	for _, m := range b.requests[1][1:] {
		contents = append(contents, m.Content)
	}
	if len(contents) < 3 || contents[0] != "first" || contents[1] != "one" {
		t.Errorf("second request %q", contents)
	}
	var res struct {
		History []chat.Message `json:"history"`
	}
	if err := c.conn.Call(context.Background(), "_hackl/history", map[string]any{"sessionId": id}, &res); err != nil || len(res.History) != 4 || res.History[3].Content != "two" {
		t.Errorf("%+v %v", res, err)
	}
	if err := c.conn.Call(context.Background(), "_hackl/close", map[string]any{"sessionId": id}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Call(context.Background(), "_hackl/history", map[string]any{"sessionId": id}, &res); err == nil {
		t.Error("closed session still answers")
	}
}

func TestALoadedSessionReplaysAndContinuesTheConversation(t *testing.T) {
	b := &scripted{answers: []chat.Completion{{Content: "again"}}}
	c, _ := start(t, b, "once")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	saved := sessions.New(c.root, "ask", "m")
	saved.History = []chat.Message{{Role: chat.User, Content: "earlier"}, {Role: chat.Assistant, Content: "answer"}}
	if err := saved.Save(); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Call(context.Background(), "session/load", map[string]any{"sessionId": saved.ID, "cwd": c.root, "mcpServers": []any{}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.kinds(), ","); got != "user_message_chunk,agent_message_chunk" {
		t.Errorf("replay %s", got)
	}
	ask(t, c, saved.ID, "more", nil)
	if first := b.requests[0][1]; first.Content != "earlier" {
		t.Errorf("history not continued: %+v", first)
	}
	if err := c.conn.Call(context.Background(), "session/load", map[string]any{"sessionId": "no-such", "cwd": c.root}, nil); err == nil {
		t.Error("loaded a session that does not exist")
	}
}
