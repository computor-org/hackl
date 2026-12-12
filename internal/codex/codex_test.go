package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/chat"
)

// The test binary doubles as a fake `codex app-server`.
func TestMain(m *testing.M) {
	if os.Getenv("HACKL_FAKE_CODEX") == "1" {
		fakeAppServer()
		return
	}
	os.Exit(m.Run())
}

func fakeAppServer() {
	send := func(v any) { b, _ := json.Marshal(v); fmt.Println(string(b)) }
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m map[string]any
		json.Unmarshal(in.Bytes(), &m)
		switch m["method"] {
		case "initialize":
			send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{}})
		case "thread/start":
			send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{"thread": map[string]any{"id": "th"}}})
		case "turn/start":
			p := m["params"].(map[string]any)
			text := p["input"].([]any)[0].(map[string]any)["text"].(string)
			send(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{}})
			send(map[string]any{"jsonrpc": "2.0", "id": 99, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": "th"}})
			for _, d := range []string{"Do", "ne", " (" + fmt.Sprint(strings.Count(text, "[system]")) + ")"} {
				send(map[string]any{"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": map[string]any{"threadId": "th", "delta": d}})
			}
			send(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{"threadId": "th"}})
		}
	}
}

func TestCodexTurnStreamsTheAnswerAndRefusesApprovals(t *testing.T) {
	exe, _ := os.Executable()
	t.Setenv("HACKL_FAKE_CODEX", "1")
	b := &Backend{Command: exe, Model: "gpt-x"}
	defer b.Close()
	var deltas []string
	c, err := b.Complete(context.Background(), []chat.Message{{Role: chat.System, Content: "sys"}, {Role: chat.User, Content: "hi"}}, chat.Options{
		OnDelta: func(k chat.DeltaKind, s string) error { deltas = append(deltas, s); return nil },
	})
	if err != nil || c.Content != "Done (1)" || strings.Join(deltas, "") != "Done (1)" {
		t.Fatal(c, err, deltas)
	}
	c, err = b.Complete(context.Background(), []chat.Message{{Role: chat.User, Content: "again"}}, chat.Options{})
	if err != nil || c.Content != "Done (0)" {
		t.Fatal(c, err)
	}
	start := time.Now()
	b.Close()
	if time.Since(start) > time.Second {
		t.Error("close waited for the kill timeout")
	}
}

func TestInputFlattensTheConversation(t *testing.T) {
	in := Input([]chat.Message{{Role: chat.System, Content: "s"}, {Role: chat.User, Content: "u"}, {Role: chat.Assistant, Content: "a"}})
	if in[0]["text"] != "[system]\ns\n\nu\n\n[assistant previous turn]\na" {
		t.Error(in)
	}
}

func TestCatalogAndConfigModels(t *testing.T) {
	models, windows := ParseCatalog(map[string]any{"models": []any{
		map[string]any{"slug": "gpt-a", "visibility": "list", "context_window": 400000.0, "effective_context_window_percent": 95.0},
		map[string]any{"slug": "hidden", "visibility": "hide"},
	}})
	if !reflect.DeepEqual(models, []string{"gpt-a"}) || windows["gpt-a"] != 380000 {
		t.Error(models, windows)
	}
	if got := ModelsFromTOML("# c\nmodel = \"gpt-b\"\n[profiles.x]\nmodel = \"qwen\"\n"); !reflect.DeepEqual(got, []string{"gpt-b"}) {
		t.Error(got)
	}
	if got := ModelsFromTOML("[profiles.x]\nmodel = \"qwen\"\n"); got != nil {
		t.Error(got)
	}
}
