package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/tools"
)

type echo struct{}

func (echo) Complete(ctx context.Context, msgs []chat.Message, o chat.Options) (chat.Completion, error) {
	text := "You said: " + msgs[len(msgs)-1].Content[strings.LastIndex(msgs[len(msgs)-1].Content, "\n")+1:]
	if o.OnDelta != nil {
		o.OnDelta(chat.Answer, text)
	}
	return chat.Completion{Content: text}, nil
}

func (echo) Close() error { return nil }

func start(t *testing.T) *Server {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	s, err := Start(Options{Port: 0, Model: "echo", NewSession: func(ask tools.Approver) *agent.Session {
		return &agent.Session{Backend: echo{}, Root: root, Ask: ask, Settings: agent.Settings{ContextTokens: 8192}}
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// dial opens a WebSocket the way a browser on the same machine does.
func dial(t *testing.T, s *Server, token, origin string) (net.Conn, *bufio.Reader, int) {
	t.Helper()
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", s.Port))
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 16)
	rand.Read(key)
	fmt.Fprintf(c, "GET /?token=%s HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nOrigin: %s\r\n\r\n",
		token, s.Port, base64.StdEncoding.EncodeToString(key), origin)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, r, resp.StatusCode
}

func send(c net.Conn, v any) {
	payload, _ := json.Marshal(v)
	mask := []byte{1, 2, 3, 4}
	frame := []byte{0x81}
	if len(payload) < 126 {
		frame = append(frame, 0x80|byte(len(payload)))
	} else {
		frame = append(frame, 0x80|126)
		frame = binary.BigEndian.AppendUint16(frame, uint16(len(payload)))
	}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	c.Write(frame)
}

func receive(t *testing.T, r *bufio.Reader) map[string]any {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		t.Fatal(err)
	}
	n := int(head[1] & 0x7f)
	if n == 126 {
		var b [2]byte
		io.ReadFull(r, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	} else if n == 127 {
		var b [8]byte
		io.ReadFull(r, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	payload := make([]byte, n)
	io.ReadFull(r, payload)
	var m map[string]any
	json.Unmarshal(payload, &m)
	return m
}

func TestAPromptRunsOverTheWebSocket(t *testing.T) {
	s := start(t)
	c, r, code := dial(t, s, s.Token, "http://127.0.0.1")
	if code != http.StatusSwitchingProtocols {
		t.Fatal(code)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if m := receive(t, r); m["type"] != "state" || m["model"] != "echo" || m["yoloAllowed"] != false {
		t.Fatalf("%v", m)
	}
	send(c, map[string]any{"type": "prompt", "prompt": "hello", "mode": "ask"})
	var done map[string]any
	for done == nil {
		if m := receive(t, r); m["type"] == "done" {
			done = m
		}
	}
	if done["content"] != "You said: hello" {
		t.Errorf("%v", done)
	}
	send(c, map[string]any{"type": "prompt", "prompt": "run it", "mode": "yolo"})
	if m := receive(t, r); m["type"] != "error" || !strings.Contains(m["message"].(string), "--allow-yolo") {
		t.Errorf("%v", m)
	}
}

func TestTheSocketNeedsTheTokenAndALoopbackOrigin(t *testing.T) {
	s := start(t)
	for _, c := range []struct{ token, origin string }{{"wrong", "http://127.0.0.1"}, {s.Token, "https://evil.example"}} {
		conn, _, code := dial(t, s, c.token, c.origin)
		conn.Close()
		if code != http.StatusUnauthorized {
			t.Errorf("%+v: %d", c, code)
		}
	}
}

func TestTheTokenBecomesACookieAndTheHostIsChecked(t *testing.T) {
	s := start(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || !strings.Contains(resp.Header.Get("Set-Cookie"), "HttpOnly") || resp.Header.Get("Location") != "/" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", s.Port), nil)
	req.Host = "evil.example"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("rebinding host: %d", resp.StatusCode)
	}
	resp, _ = http.Get(fmt.Sprintf("http://127.0.0.1:%d/vendor/katex.min.js", s.Port))
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}
