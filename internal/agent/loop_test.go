package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/tools"
)

// script answers each request with the next completion, streaming its
// content in small pieces.
type script struct {
	mu       sync.Mutex
	answers  []chat.Completion
	requests [][]chat.Message
	options  []chat.Options
	refuse   bool
}

func (s *script) Complete(ctx context.Context, msgs []chat.Message, o chat.Options) (chat.Completion, error) {
	s.mu.Lock()
	s.requests = append(s.requests, append([]chat.Message(nil), msgs...))
	s.options = append(s.options, o)
	if s.refuse && len(o.Tools) > 0 {
		s.mu.Unlock()
		return chat.Completion{}, errors.New("The endpoint http://x/v1 returned HTTP 400: tools are not supported by this template")
	}
	if len(s.answers) == 0 {
		s.mu.Unlock()
		return chat.Completion{Content: "done"}, nil
	}
	c := s.answers[0]
	s.answers = s.answers[1:]
	s.mu.Unlock()
	if o.OnDelta != nil {
		var sent strings.Builder
		for i := 0; i < len(c.Content); i += 7 {
			piece := c.Content[i:min(i+7, len(c.Content))]
			sent.WriteString(piece)
			if err := o.OnDelta(chat.Answer, piece); err != nil {
				return chat.Completion{Content: sent.String()}, err
			}
		}
	}
	return c, nil
}

func (s *script) Close() error { return nil }

func native(calls ...chat.ToolCall) chat.Completion { return chat.Completion{ToolCalls: calls} }

func call(id, name, args string) chat.ToolCall {
	return chat.ToolCall{ID: id, Name: name, Arguments: args}
}

func record(results map[string]tools.Result) (Runner, *[]string) {
	var mu sync.Mutex
	var order []string
	return func(ctx context.Context, c tools.Call) tools.Result {
		mu.Lock()
		order = append(order, c.Name+" "+c.Summary())
		mu.Unlock()
		if r, ok := results[c.Name]; ok {
			return r
		}
		return tools.Result{OK: true, Content: "result of " + c.Summary()}
	}, &order
}

func start() []chat.Message {
	return []chat.Message{{Role: chat.System, Content: "sys"}, {Role: chat.User, Content: "fix it"}}
}

func TestNativeCallsRunAndAnswerWithToolMessages(t *testing.T) {
	b := &script{answers: []chat.Completion{
		native(call("a", "read_file", `{"path":"x.f90"}`), call("b", "search_files", `{"query":"foo"}`)),
		{Content: "Fixed."},
	}}
	run, order := record(nil)
	l := &Loop{Backend: b, Native: true, Specs: tools.Specs(true, true, false, false), Run: run, MaxToolCalls: 10}
	a, err := l.Turn(context.Background(), start())
	if err != nil || a.Content != "Fixed." {
		t.Fatal(a, err)
	}
	if len(*order) != 2 {
		t.Fatal(*order)
	}
	second := b.requests[1]
	if second[2].Role != chat.Assistant || len(second[2].ToolCalls) != 2 || second[3].ToolCallID != "a" || second[4].ToolCallID != "b" {
		t.Fatalf("%+v", second[2:])
	}
	if len(b.options[0].Tools) == 0 {
		t.Error("no tool schemas sent")
	}
	if len(a.Transcript) != 3 {
		t.Errorf("transcript %+v", a.Transcript)
	}
}

func TestReadOnlyCallsRunConcurrentlyAndWritesWaitForThem(t *testing.T) {
	var active, peak int32
	var events []string
	var mu sync.Mutex
	run := func(ctx context.Context, c tools.Call) tools.Result {
		n := atomic.AddInt32(&active, 1)
		for {
			p := atomic.LoadInt32(&peak)
			if n <= p || atomic.CompareAndSwapInt32(&peak, p, n) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		atomic.AddInt32(&active, -1)
		mu.Lock()
		events = append(events, c.Name)
		mu.Unlock()
		return tools.Result{OK: true, Content: "ok"}
	}
	b := &script{answers: []chat.Completion{native(
		call("1", "read_file", `{"path":"a"}`), call("2", "read_file", `{"path":"b"}`), call("3", "read_file", `{"path":"c"}`),
		call("4", "replace_text", `{"path":"a","old_text":"x","new_text":"y"}`))}}
	l := &Loop{Backend: b, Native: true, Run: run, MaxToolCalls: 10}
	if _, err := l.Turn(context.Background(), start()); err != nil {
		t.Fatal(err)
	}
	if peak < 3 {
		t.Errorf("peak concurrency %d", peak)
	}
	if events[len(events)-1] != "replace_text" {
		t.Errorf("order %v", events)
	}
}

func TestTextCallsAreParsedAndAnsweredInOneMessage(t *testing.T) {
	b := &script{answers: []chat.Completion{
		{Content: `HACKL_TOOL {"name":"read_file","path":"a.py"}` + "\n" + `HACKL_TOOL {"name":"read_file","path":"b.py"}`},
		{Content: "Both read."},
	}}
	run, order := record(nil)
	l := &Loop{Backend: b, Run: run, MaxToolCalls: 10}
	a, err := l.Turn(context.Background(), start())
	if err != nil || a.Content != "Both read." || len(*order) != 2 {
		t.Fatal(a, err, *order)
	}
	reply := b.requests[1][3]
	if reply.Role != chat.User || strings.Count(reply.Content, "HACKL_TOOL_RESULT read_file ok") != 2 {
		t.Fatal(reply.Content)
	}
	if len(b.options[0].Tools) != 0 {
		t.Error("tool schemas sent in text mode")
	}
}

func TestAnInventedToolResultIsCutOff(t *testing.T) {
	b := &script{answers: []chat.Completion{
		{Content: `HACKL_TOOL {"name":"read_file","path":"a.py"}` + "\nHACKL_TOOL_RESULT read_file ok\n\nprint('made up')"},
		{Content: "ok"},
	}}
	run, _ := record(nil)
	l := &Loop{Backend: b, Run: run, MaxToolCalls: 10}
	l.Turn(context.Background(), start())
	if got := b.requests[1][2].Content; strings.Contains(got, "made up") {
		t.Errorf("assistant message kept the invented result: %q", got)
	}
}

func TestForeignMarkupIsReadAsACall(t *testing.T) {
	b := &script{answers: []chat.Completion{
		{Content: "<tool_call>\n<function=read_file>\n<parameter=path>\nsrc/a.f90\n</parameter>\n</function>\n</tool_call>"},
		{Content: "ok"},
	}}
	run, order := record(nil)
	l := &Loop{Backend: b, Run: run, MaxToolCalls: 10}
	l.Turn(context.Background(), start())
	if len(*order) != 1 || (*order)[0] != "read_file src/a.f90" {
		t.Error(*order)
	}
}

func TestRepeatedCallsGetAHintThenEndTheTurn(t *testing.T) {
	same := native(call("x", "run_command", `{"cmd":"make test"}`))
	b := &script{answers: []chat.Completion{same, same, same, same, same, {Content: "gave up"}}}
	run, order := record(nil)
	l := &Loop{Backend: b, Native: true, Run: run, MaxToolCalls: 50}
	a, err := l.Turn(context.Background(), start())
	if err != nil {
		t.Fatal(err)
	}
	if len(*order) != 2 {
		t.Errorf("ran %d times", len(*order))
	}
	if a.Content != "gave up" {
		t.Error(a.Content)
	}
	hint := b.requests[3][len(b.requests[3])-1]
	if hint.Role != chat.Tool || !strings.Contains(hint.Content, "several times in a row") {
		t.Errorf("%+v", hint)
	}
}

func TestToolBudgetForcesAPlainAnswer(t *testing.T) {
	b := &script{answers: []chat.Completion{
		native(call("1", "read_file", `{"path":"a"}`)),
		native(call("2", "read_file", `{"path":"b"}`)),
		{Content: "Summary without tools."},
	}}
	run, order := record(nil)
	l := &Loop{Backend: b, Native: true, Run: run, MaxToolCalls: 1}
	a, _ := l.Turn(context.Background(), start())
	if len(*order) != 1 || a.Content != "Summary without tools." {
		t.Error(*order, a.Content)
	}
	if len(b.options[2].Tools) != 0 {
		t.Error("forced answer offered tools")
	}
}

func TestRepetitionIsCutAndTheModelContinues(t *testing.T) {
	loop := strings.Repeat("The same paragraph again and again, with no end in sight at all. ", 40)
	b := &script{answers: []chat.Completion{{Content: loop}, {Content: "Done now."}}}
	run, _ := record(nil)
	l := &Loop{Backend: b, Run: run, MaxToolCalls: 10}
	a, _ := l.Turn(context.Background(), start())
	if a.Content != "Done now." {
		t.Error(a.Content)
	}
	if cut := b.requests[1][2].Content; len(cut) >= len(loop) {
		t.Errorf("not cut: %d", len(cut))
	}
	if !strings.Contains(b.requests[1][3].Content, "repeating itself") {
		t.Error(b.requests[1][3].Content)
	}
}

func TestRepetitionCutNeedsThreeCopies(t *testing.T) {
	p := strings.Repeat("x", 100) + strings.Repeat("abcdefghij", 40)
	if RepetitionCut(p+p) >= 0 {
		t.Error("two copies cut")
	}
	if c := RepetitionCut(strings.Repeat("y", 50) + p + p + p); c < 0 || c > 1000 {
		t.Error(c)
	}
}

func TestServerWithoutToolSupportFallsBackToText(t *testing.T) {
	b := &script{refuse: true, answers: []chat.Completion{
		{Content: `HACKL_TOOL {"name":"read_file","path":"a"}`},
		{Content: "ok"},
	}}
	run, order := record(nil)
	failed := false
	l := &Loop{Backend: b, Native: true, Specs: tools.Specs(false, false, false, false), Run: run, MaxToolCalls: 10, TextSystem: "text sys", NativeFailed: func(error) { failed = true }}
	a, err := l.Turn(context.Background(), start())
	if err != nil || a.Content != "ok" || !failed || len(*order) != 1 {
		t.Fatal(a, err, failed, *order)
	}
	if b.requests[len(b.requests)-1][0].Content != "text sys" {
		t.Error("system prompt not switched")
	}
}

func TestInvalidNativeArgumentsAreReported(t *testing.T) {
	ws := t.TempDir()
	s := &Session{Backend: &script{answers: []chat.Completion{
		native(call("1", "read_file", `{"path":`)),
		{Content: "sorry"},
	}}, Root: ws, Settings: Settings{Native: true, ContextTokens: 32768}}
	var results []Event
	s.Turn(context.Background(), TurnInput{Prompt: "read", Mode: prompt.Ask}, func(e Event) {
		if e.Type == EvToolResult {
			results = append(results, e)
		}
	})
	if len(results) != 1 || results[0].OK || !strings.Contains(results[0].Reason, "not valid JSON") {
		t.Errorf("%+v", results)
	}
}

func TestACutOffCallGoesBackAsValidJSON(t *testing.T) {
	b := &script{answers: []chat.Completion{native(call("1", "read_file", `{"path":"a.f90","end_line":78`)), {Content: "done"}}}
	run, _ := record(nil)
	l := &Loop{Backend: b, Native: true, Specs: tools.Specs(true, true, false, false), Run: run, MaxToolCalls: 8}
	if _, err := l.Turn(context.Background(), start()); err != nil {
		t.Fatal(err)
	}
	replayed := b.requests[1][2].ToolCalls[0].Arguments
	if replayed != "{}" {
		t.Errorf("replayed arguments %q", replayed)
	}
}

func TestSessionEditsFilesAndRefusesEditsInAskMode(t *testing.T) {
	ws := t.TempDir()
	os.Mkdir(filepath.Join(ws, ".git"), 0o755)
	os.WriteFile(filepath.Join(ws, "a.py"), []byte("x = 1\n"), 0o644)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	edit := native(call("1", "replace_text", `{"path":"a.py","old_text":"x = 1","new_text":"x = 2"}`))
	for _, mode := range []prompt.Mode{prompt.Ask, prompt.Edit} {
		s := &Session{Backend: &script{answers: []chat.Completion{edit, {Content: "ok"}}}, Root: ws, Settings: Settings{Native: true, ContextTokens: 32768}}
		var res Event
		s.Turn(context.Background(), TurnInput{Prompt: "change x", Mode: mode}, func(e Event) {
			if e.Type == EvToolResult {
				res = e
			}
		})
		got, _ := os.ReadFile(filepath.Join(ws, "a.py"))
		if mode == prompt.Ask && (res.OK || string(got) != "x = 1\n") {
			t.Errorf("ask mode edited: %+v %q", res, got)
		}
		if mode == prompt.Edit && (!res.OK || string(got) != "x = 2\n") {
			t.Errorf("edit mode: %+v %q", res, got)
		}
	}
}

func TestTheSessionSettingBoundsATurnWithoutItsOwnBound(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a"), []byte("x\n"), 0o644)
	b := &script{answers: []chat.Completion{
		native(call("1", "read_file", `{"path":"a"}`)),
		native(call("2", "read_file", `{"path":"a"}`)),
		{Content: "done"},
	}}
	s := &Session{Backend: b, Root: ws, Settings: Settings{Native: true, ContextTokens: 32768, MaxToolCalls: 1}}
	ran := 0
	s.Turn(context.Background(), TurnInput{Prompt: "read a", Mode: prompt.Ask}, func(e Event) {
		if e.Type == EvToolResult {
			ran++
		}
	})
	if ran != 1 {
		t.Errorf("%d tool calls ran, want 1", ran)
	}
}

func TestSessionRefusesPrivateWorkspacesForRemoteModels(t *testing.T) {
	ws := t.TempDir()
	b := &script{}
	s := &Session{Backend: b, Root: ws, Settings: Settings{Remote: true, PrivatePaths: []string{filepath.Dir(ws)}}}
	a, _ := s.Turn(context.Background(), TurnInput{Prompt: "hi", Mode: prompt.Ask}, nil)
	if !strings.Contains(a.Content, "private path") || len(b.requests) != 0 {
		t.Error(a.Content, len(b.requests))
	}
}

func TestOnlyModesWithoutAShellGetAFileList(t *testing.T) {
	ws := t.TempDir()
	os.WriteFile(filepath.Join(ws, "a.f90"), []byte("end\n"), 0o644)
	for mode, want := range map[prompt.Mode]bool{prompt.Work: true, prompt.Agent: false} {
		b := &script{answers: []chat.Completion{{Content: "ok"}}}
		s := &Session{Backend: b, Root: ws, Settings: Settings{Native: true, ContextTokens: 32768}}
		s.Turn(context.Background(), TurnInput{Prompt: "list the files", Mode: mode}, nil)
		var user string
		for _, m := range b.requests[0] {
			if m.Role == chat.User {
				user += m.Content
			}
		}
		if strings.Contains(user, "a.f90") != want || strings.Contains(user, "file name match") {
			t.Errorf("%s: %q", mode, user)
		}
	}
}

func TestOrientationPrompts(t *testing.T) {
	for p, want := range map[string]bool{"list the files": true, "Where am I?": true, "what is this project": true, "fix the bug": false} {
		if IsOrientationPrompt(p) != want {
			t.Errorf("%q", p)
		}
	}
}

// cutting answers the first request with a tool call cut at its limit.
type cutting struct{ script }

func (c *cutting) Complete(ctx context.Context, msgs []chat.Message, o chat.Options) (chat.Completion, error) {
	if len(c.requests) == 0 {
		c.requests = append(c.requests, msgs)
		if o.MaxCallArguments == 0 {
			return chat.Completion{}, errors.New("no limit set")
		}
		return chat.Completion{ToolCalls: []chat.ToolCall{call("1", "create_file", `{"path":"a.f90","content":"`)}}, chat.ErrCallTooLong
	}
	return c.script.Complete(ctx, msgs, o)
}

func TestACallPastItsLimitIsDroppedAndTheModelIsTold(t *testing.T) {
	b := &cutting{script{answers: []chat.Completion{{Content: "done"}}}}
	run, order := record(nil)
	l := &Loop{Backend: b, Native: true, Specs: tools.Specs(true, true, false, false), Run: run, MaxToolCalls: 8}
	a, err := l.Turn(context.Background(), start())
	if err != nil || a.Content != "done" || len(*order) != 0 {
		t.Fatal(a, err, *order)
	}
	told := b.requests[1]
	last := told[len(told)-1]
	if len(told[len(told)-2].ToolCalls) != 0 || !strings.Contains(last.Content, "was cut") {
		t.Fatalf("%+v", told[2:])
	}
}

func TestOldToolOutputsAreHiddenInBatches(t *testing.T) {
	big := "exit 0 (bwrap), 0.0 s, 40 lines of output\n" + strings.Repeat("x", 500)
	msgs := []chat.Message{{Role: chat.System, Content: "s"}, {Role: chat.User, Content: "u"}}
	for i := 0; i < 2*keepOutputs-1; i++ {
		msgs = append(msgs, chat.Message{Role: chat.Tool, Content: big})
	}
	hideOldOutputs(msgs)
	if strings.Contains(msgs[2].Content, "hidden") {
		t.Fatal("hid outputs before a full batch")
	}
	msgs = append(msgs, chat.Message{Role: chat.Tool, Content: big})
	hideOldOutputs(msgs)
	for i, m := range msgs[2:] {
		if hidden := strings.HasSuffix(m.Content, hiddenNote); hidden != (i < keepOutputs) {
			t.Errorf("output %d hidden=%v", i, hidden)
		}
	}
	if !strings.HasPrefix(msgs[2].Content, "exit 0 (bwrap)") {
		t.Error(msgs[2].Content)
	}
}
