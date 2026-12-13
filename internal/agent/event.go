// Package agent runs a turn: it sends the conversation to the model, runs
// the tools the model calls, and repeats until the model answers.
package agent

import "github.com/computor-org/hackl/internal/prompt"

// Event is a serializable turn event. Frontends render it, and the editor
// protocol forwards it as it is.
type Event struct {
	Type string `json:"type"`
	// phase, delta
	Text string `json:"text,omitempty"`
	// error
	Message string `json:"message,omitempty"`
	// delta: "answer" or "reasoning"
	Channel string `json:"channel,omitempty"`
	// tool_call, tool_result
	ID     string         `json:"id,omitempty"`
	Name   string         `json:"name,omitempty"`
	Args   string         `json:"args,omitempty"`
	Input  map[string]any `json:"input,omitempty"`
	OK     bool           `json:"ok,omitempty"`
	Reason string         `json:"reason,omitempty"`
	Output string         `json:"output,omitempty"`
	// token_budget
	InputTokens      int `json:"inputTokens,omitempty"`
	MaxContextTokens int `json:"maxContextTokens,omitempty"`
	// usage: one model request
	PromptTokens     int `json:"promptTokens,omitempty"`
	CompletionTokens int `json:"completionTokens,omitempty"`
	CachedTokens     int `json:"cachedTokens,omitempty"`
	// done
	Content     string              `json:"content,omitempty"`
	Reasoning   string              `json:"reasoning,omitempty"`
	Annotations *prompt.Annotations `json:"annotations,omitempty"`
}

// Event types.
const (
	EvPhase       = "phase"
	EvDelta       = "delta"
	EvToolCall    = "tool_call"
	EvToolResult  = "tool_result"
	EvTokenBudget = "token_budget"
	EvUsage       = "usage"
	EvDone        = "done"
	EvError       = "error"
)
