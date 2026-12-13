package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/tools"
)

// Runner runs one tool call.
type Runner func(context.Context, tools.Call) tools.Result

type callKey struct{}

// CallID is the id of the tool call a context runs in, so an approval can
// name the call it is for.
func CallID(ctx context.Context) string {
	id, _ := ctx.Value(callKey{}).(string)
	return id
}

// Loop is one turn's configuration.
type Loop struct {
	Backend chat.Backend
	// Native sends tool schemas and reads native calls. Text calls in the
	// answer are read either way, since some servers pass them through.
	Native bool
	Specs  []chat.ToolSpec
	Known  func(name string) bool
	Run    Runner
	// MaxToolCalls bounds the calls of one turn.
	MaxToolCalls  int
	ContextTokens int
	Emit          func(Event)
	// NativeFailed is called when the server refused tool schemas and the
	// loop fell back to the text protocol, so the caller can stay there.
	NativeFailed func(error)
	// TextSystem replaces the system prompt after such a fallback.
	TextSystem string
}

// Answer is a turn's result.
type Answer struct {
	Content   string
	Reasoning string
	// Transcript holds the turn's calls and results for the history. Without
	// them a later turn sees answers quoting command output but no call, and
	// the model imitates that by inventing output.
	Transcript []chat.Message
	// Annotations are set when the turn asked for them.
	Annotations *prompt.Annotations
}

const (
	historyResultChars = 2000
	repeatLimit        = 4
	repeatCheckEvery   = 256
	repeatTail         = 400
	maxInvalid         = 2
	// maxCallArguments cuts a call that degenerated into repeated keys well
	// before the answer limit, while a file of about 1000 lines still fits.
	maxCallArguments = 40000
)

var errEarlyStop = errors.New("early stop")

// Turn runs the loop on msgs, which end with the user's prompt.
func (l *Loop) Turn(ctx context.Context, msgs []chat.Message) (Answer, error) {
	msgs = append([]chat.Message(nil), msgs...)
	emit := l.Emit
	if emit == nil {
		emit = func(Event) {}
	}
	var transcript []chat.Message
	var last *lastResult
	lastSig, repeated, compactions, used, textCalls, cuts := "", 0, 0, 0, 0, 0
	invalid := map[string]int{}
	for {
		if err := ctx.Err(); err != nil {
			return Answer{}, err
		}
		if c := compact(ctx, l.Backend, msgs, l.ContextTokens, compactions); c.compacted {
			msgs, compactions = c.messages, compactions+1
			how := "Context compacted"
			if c.fallback {
				how = "Context compacted by deterministic pruning"
			}
			emit(Event{Type: EvPhase, Text: fmt.Sprintf("%s (~%d -> ~%d tokens).", how, c.beforeTokens, c.afterTk)})
		}
		if !l.Native && l.TextSystem != "" && len(msgs) > 0 && msgs[0].Role == chat.System {
			msgs[0].Content = l.TextSystem
		}
		step, err := l.request(ctx, msgs, emit, l.Native)
		if err != nil {
			return Answer{}, err
		}
		if step.cut != nil {
			if cuts++; cuts > maxInvalid {
				break
			}
			msgs = append(msgs, chat.Message{Role: chat.Assistant, Content: step.content, Reasoning: step.reasoning},
				chat.Message{Role: chat.User, Content: cutMessage(step.cut)})
			continue
		}
		if step.repeated {
			msgs = append(msgs, chat.Message{Role: chat.Assistant, Content: step.content},
				chat.Message{Role: chat.User, Content: "HACKL_TOOL_RESULT repetition error\n\nYour answer started repeating itself and was cut. Continue with the next tool call, or give the final answer."})
			continue
		}
		calls := step.calls
		for i := range calls {
			if calls[i].ID == "" {
				textCalls++
				calls[i].ID = fmt.Sprintf("hackl_%d", textCalls)
			}
		}
		if len(calls) == 0 {
			// Unreadable tool markup gets a correction, twice at most.
			if tools.ContainsToolCall(step.content) {
				invalid[step.content]++
				msgs = append(msgs, chat.Message{Role: chat.Assistant, Content: step.content})
				if invalid[step.content] > maxInvalid {
					break
				}
				msgs = append(msgs, chat.Message{Role: chat.User, Content: "HACKL_TOOL_RESULT invalid error\n\n" + invalidReason(step.content) + " Call the tool again with valid arguments, or answer in plain text."})
				continue
			}
			a := step.answer(last)
			a.Transcript = transcript
			return a, nil
		}
		sig := signature(calls)
		if sig == lastSig {
			repeated++
		} else {
			repeated = 1
		}
		lastSig = sig
		assistant := step.assistantMessage()
		msgs = append(msgs, assistant)
		if repeated > repeatLimit {
			msgs = append(msgs, l.withheld(calls, step.native)...)
			break
		}
		// A third identical step in a row gets its results withheld and a
		// hint, so the model can change course; only a loop that ignores
		// it ends the turn.
		if repeated > 2 {
			msgs = append(msgs, l.withheld(calls, step.native)...)
			continue
		}
		if used+len(calls) > l.MaxToolCalls {
			msgs = append(msgs, l.withheld(calls, step.native)...)
			break
		}
		used += len(calls)
		results := l.runAll(ctx, step.calls, emit)
		if err := ctx.Err(); err != nil {
			return Answer{}, err
		}
		replies := resultMessages(step.calls, results, step.native)
		msgs = append(msgs, replies...)
		hideOldOutputs(msgs)
		transcript = append(transcript, assistant)
		for _, r := range replies {
			transcript = append(transcript, forHistory(r))
		}
		last = &lastResult{call: step.calls[len(step.calls)-1], result: results[len(results)-1]}
		emit(Event{Type: EvTokenBudget, InputTokens: EstimateTokens(msgs), MaxContextTokens: l.ContextTokens})
	}
	a, err := l.forceFinal(ctx, msgs, last, emit)
	a.Transcript = transcript
	return a, err
}

type lastResult struct {
	call   tools.Call
	result tools.Result
}

func signature(calls []tools.Call) string {
	parts := make([]string, len(calls))
	for i, c := range calls {
		parts[i] = c.Signature()
	}
	return strings.Join(parts, "\n")
}

// withheld answers every call of a step that will not run, so native
// histories stay well-formed.
func (l *Loop) withheld(calls []tools.Call, native bool) []chat.Message {
	results := make([]tools.Result, len(calls))
	for i, c := range calls {
		results[i] = tools.Fail("You made this exact call several times in a row; its result is above and will not change.\nChange the arguments (another line range, path or query), take the next step, or answer.")
		if c.Name == "" {
			results[i] = tools.Fail("Not run.")
		}
	}
	return resultMessages(calls, results, native)
}

func invalidReason(content string) string {
	if regexp.MustCompile(`"name"\s*:\s*"search_files"`).MatchString(content) && regexp.MustCompile(`"query"\s*:\s*"\s*"`).MatchString(content) {
		return "Invalid search_files request: query must not be empty."
	}
	return "Invalid tool request."
}

// runAll runs read-only calls concurrently and the others in order, each
// after the reads before it.
func (l *Loop) runAll(ctx context.Context, calls []tools.Call, emit func(Event)) []tools.Result {
	results := make([]tools.Result, len(calls))
	var wg sync.WaitGroup
	run := func(i int) {
		c := calls[i]
		emit(Event{Type: EvToolCall, ID: c.ID, Name: c.Name, Args: c.Summary(), Input: c.Args})
		r := l.Run(context.WithValue(ctx, callKey{}, c.ID), c)
		results[i] = r
		ev := Event{Type: EvToolResult, ID: c.ID, Name: c.Name, Args: c.Summary(), OK: r.OK, Output: r.Content}
		if !r.OK {
			ev.Reason = failureReason(r.Content)
		}
		emit(ev)
	}
	for i, c := range calls {
		if tools.ReadOnly(c.Name) {
			wg.Add(1)
			go func() { defer wg.Done(); run(i) }()
			continue
		}
		wg.Wait()
		run(i)
	}
	wg.Wait()
	return results
}

// failureReason is the first line of a failed result, short enough for one
// terminal line.
func failureReason(content string) string {
	for _, line := range strings.Split(content, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			if len(line) > 120 {
				return line[:117] + "..."
			}
			return line
		}
	}
	return "the tool returned no reason"
}

// resultMessages returns results as tool messages for native calls, or as
// one user message for text calls. Images follow in a user message, since
// tool messages cannot carry them on most servers.
func resultMessages(calls []tools.Call, results []tools.Result, native bool) []chat.Message {
	var out []chat.Message
	var images []string
	var texts []string
	for i, c := range calls {
		r := results[i]
		images = append(images, r.Images...)
		if native {
			status := ""
			if !r.OK {
				status = "error: "
			}
			out = append(out, chat.Message{Role: chat.Tool, ToolCallID: c.ID, Content: status + r.Content})
		} else {
			texts = append(texts, tools.ResultText(c, r))
		}
	}
	if !native {
		out = append(out, chat.Message{Role: chat.User, Content: strings.Join(texts, "\n\n"), Images: images})
	} else if len(images) > 0 {
		out = append(out, chat.Message{Role: chat.User, Content: "The images from the tool results above.", Images: images})
	}
	return out
}

func forHistory(m chat.Message) chat.Message {
	if len(m.Content) > historyResultChars {
		m.Content = m.Content[:historyResultChars] + "\n[... cut in the history]"
	}
	m.Images = nil
	return m
}

func finalContent(answer string, last *lastResult) string {
	if t := strings.TrimSpace(answer); t != "" {
		return t
	}
	if last == nil {
		return "I did not receive usable assistant text from the model."
	}
	if !last.result.OK {
		return "I could not complete the request: " + last.result.Content
	}
	return fmt.Sprintf("I ran %s %s, but the model did not provide a final answer. Last tool result:\n%s", last.call.Name, last.call.Summary(), last.result.Content)
}

func (l *Loop) forceFinal(ctx context.Context, msgs []chat.Message, last *lastResult, emit func(Event)) (Answer, error) {
	if err := ctx.Err(); err != nil {
		return Answer{}, err
	}
	emit(Event{Type: EvPhase, Text: "Forcing final answer..."})
	nudged := append(append([]chat.Message(nil), msgs...), chat.Message{Role: chat.User, Content: "Stop. Answer now in plain text. Do not call tools."})
	step, err := l.request(ctx, nudged, emit, false)
	if err != nil {
		return Answer{}, err
	}
	cleaned := tools.StripToolCalls(step.content)
	answer, reasoning := SplitReasoning(cleaned)
	if answer == "" {
		answer = cleaned
	}
	if step.reasoning != "" {
		reasoning = step.reasoning
	}
	return Answer{Content: finalContent(answer, last), Reasoning: reasoning}, nil
}

type step struct {
	content, reasoning string
	native             bool
	nativeCalls        []chat.ToolCall
	calls              []tools.Call
	repeated           bool
	// cut is set when a tool call outgrew its argument limit.
	cut *chat.CallTooLong
}

// answer is the step's text as the turn's final answer.
func (s step) answer(last *lastResult) Answer {
	answer, reasoning := SplitReasoning(s.content)
	if answer == "" {
		answer = s.content
	}
	if s.reasoning != "" {
		reasoning = s.reasoning
	}
	return Answer{Content: finalContent(answer, last), Reasoning: reasoning}
}

func (s step) assistantMessage() chat.Message {
	if s.native {
		// A call cut off mid-JSON goes back as {}: servers such as llama.cpp
		// refuse every later request that carries it.
		calls := append([]chat.ToolCall(nil), s.nativeCalls...)
		for i, c := range calls {
			if strings.TrimSpace(c.Arguments) != "" && !json.Valid([]byte(c.Arguments)) {
				calls[i].Arguments = "{}"
			}
		}
		return chat.Message{Role: chat.Assistant, Content: s.content, ToolCalls: calls, Reasoning: s.reasoning}
	}
	return chat.Message{Role: chat.Assistant, Content: s.content, Reasoning: s.reasoning}
}

// request streams one completion. withTools offers the tool schemas.
func (l *Loop) request(ctx context.Context, msgs []chat.Message, emit func(Event), withTools bool) (step, error) {
	var answer strings.Builder
	var s step
	checked, forwarded := 0, 0
	thinking := false
	o := chat.Options{OnDelta: func(kind chat.DeltaKind, text string) error {
		if kind == chat.Reasoning {
			emit(Event{Type: EvDelta, Channel: "reasoning", Text: text})
			return nil
		}
		answer.WriteString(text)
		a := answer.String()
		// A text-protocol model that writes a call's result itself is
		// inventing it; the real result comes from the tool.
		if !withTools && strings.Contains(a, "HACKL_TOOL_RESULT") && len(tools.ParseText(a, l.known)) > 0 {
			s.content = a[:strings.Index(a, "HACKL_TOOL_RESULT")]
			return errEarlyStop
		}
		// A tool call still streaming may carry repetitive file content.
		if len(a)-checked >= repeatCheckEvery && !tools.OpenToolCall.MatchString(a) {
			checked = len(a)
			if cut := RepetitionCut(a); cut >= 0 {
				s.content, s.repeated = a[:cut], true
				return errEarlyStop
			}
		}
		// Stream the answer while it cannot be a tool call or <think> block,
		// from its first visible character on.
		if strings.TrimSpace(a) == "" {
			return nil
		}
		if forwarded == 0 {
			forwarded = len(a) - len(strings.TrimLeft(a, " \t\r\n"))
		}
		if !tools.OpenToolCall.MatchString(a) && !strings.Contains(a, "<think>") && !thinking {
			if len(a) > forwarded && !couldStartMarker(a[forwarded:]) {
				emit(Event{Type: EvDelta, Channel: "answer", Text: a[forwarded:]})
				forwarded = len(a)
			}
		} else {
			thinking = true
		}
		return nil
	}}
	if withTools && l.Native {
		o.Tools, o.MaxCallArguments = l.Specs, maxCallArguments
	}
	c, err := l.Backend.Complete(ctx, msgs, o)
	if len(o.Tools) > 0 && err != nil && !errors.Is(err, errEarlyStop) && ctx.Err() == nil && toolsRefused(err) {
		// The server cannot take tool schemas: use the text protocol.
		l.Native = false
		if l.NativeFailed != nil {
			l.NativeFailed(err)
		}
		emit(Event{Type: EvPhase, Text: "The server does not take tool definitions; using text tool calls."})
		msgs = append([]chat.Message(nil), msgs...)
		if l.TextSystem != "" && len(msgs) > 0 && msgs[0].Role == chat.System {
			msgs[0].Content = l.TextSystem
		}
		return l.request(ctx, msgs, emit, false)
	}
	emit(Event{Type: EvUsage, PromptTokens: c.Usage.PromptTokens, CompletionTokens: c.Usage.CompletionTokens, CachedTokens: c.Usage.CachedTokens})
	if errors.Is(err, chat.ErrCallTooLong) {
		var cut *chat.CallTooLong
		if !errors.As(err, &cut) {
			cut = &chat.CallTooLong{Name: "tool", Limit: maxCallArguments}
		}
		return step{content: c.Content, reasoning: c.Reasoning, cut: cut}, nil
	}
	if errors.Is(err, errEarlyStop) {
		s.reasoning = c.Reasoning
		s.calls = tools.ParseText(s.content, l.known)
		return s, nil
	}
	if err != nil {
		return step{}, err
	}
	s.content, s.reasoning = c.Content, c.Reasoning
	if len(c.ToolCalls) > 0 {
		s.native, s.nativeCalls = true, c.ToolCalls
		for _, tc := range c.ToolCalls {
			s.calls = append(s.calls, nativeCall(tc, l.known))
		}
		return s, nil
	}
	s.calls = tools.ParseText(c.Content, l.known)
	if len(s.calls) == 0 && forwarded < len(c.Content) {
		answer, _ := SplitReasoning(c.Content)
		if forwarded == 0 {
			emit(Event{Type: EvDelta, Channel: "answer", Text: answer})
		} else if len(c.Content) > forwarded && !strings.Contains(c.Content, "<think>") {
			emit(Event{Type: EvDelta, Channel: "answer", Text: c.Content[forwarded:]})
		}
	}
	return s, nil
}

func (l *Loop) known(name string) bool {
	if l.Known != nil {
		return l.Known(name)
	}
	return tools.Builtin(name)
}

// couldStartMarker holds back text that may be the start of HACKL_TOOL or a
// markup tag, until the next delta shows what it is.
func couldStartMarker(s string) bool {
	tail := s[max(0, len(s)-12):]
	for _, m := range []string{"HACKL_TOOL", "<tool_call>", "<function=", "<think>"} {
		for k := 1; k < len(m) && k <= len(tail); k++ {
			if strings.HasSuffix(tail, m[:k]) {
				return true
			}
		}
	}
	return false
}

// nativeCall decodes a native call. Malformed arguments reach the tool as
// none, and the tool reports what is missing.
func nativeCall(tc chat.ToolCall, known func(string) bool) tools.Call {
	args := map[string]any{}
	if strings.TrimSpace(tc.Arguments) != "" {
		if err := json.Unmarshal([]byte(tc.Arguments), &args); err != nil {
			args = map[string]any{"_invalid": tc.Arguments}
		}
	}
	name := tools.Normalize(tc.Name)
	if !known(name) {
		args["_unknown"] = tc.Name
	}
	return tools.Call{ID: tc.ID, Name: name, Args: args}
}

var toolRefusal = regexp.MustCompile(`(?i)tool|function|jinja|template`)

func toolsRefused(err error) bool {
	m := err.Error()
	return strings.Contains(m, "HTTP 4") && toolRefusal.MatchString(m) || strings.Contains(m, "HTTP 500") && toolRefusal.MatchString(m)
}

// cutMessage tells the model which call was cut, and for a file write how
// to stay under the limit.
func cutMessage(c *chat.CallTooLong) string {
	msg := fmt.Sprintf("HACKL_TOOL_RESULT cut error\n\nYour %s call grew past %d characters and was cut.", c.Name, c.Limit)
	if c.Limit >= maxCallArguments {
		return msg + " Write a large file in parts: create it with the first part, then add the rest with replace_text."
	}
	return msg + " It repeated its arguments. Call it again with each argument once."
}

// RepetitionCut returns where to cut a looping answer, or -1. A model stuck
// in a loop writes the same passage until the output limit (Qwen once wrote
// 176k tokens in 22 minutes). When the last passage already appeared twice,
// the answer is cut after its first copy.
func RepetitionCut(text string) int {
	if len(text) < repeatTail*3 {
		return -1
	}
	tail := text[len(text)-repeatTail:]
	first := strings.Index(text, tail)
	second := strings.Index(text[first+1:], tail)
	if second < 0 {
		return -1
	}
	second += first + 1
	if second >= len(text)-repeatTail {
		return -1
	}
	return first + repeatTail
}
