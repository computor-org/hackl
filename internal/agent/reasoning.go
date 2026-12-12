package agent

import (
	"strings"

	"github.com/computor-org/hackl/internal/chat"
)

// SplitReasoning separates <think> blocks that a server left in the answer.
func SplitReasoning(content string) (answer, reasoning string) {
	var parts []string
	var b strings.Builder
	pos := 0
	for pos < len(content) {
		start := strings.Index(content[pos:], "<think>")
		if start < 0 {
			b.WriteString(content[pos:])
			break
		}
		start += pos
		b.WriteString(content[pos:start])
		body := start + len("<think>")
		end := strings.Index(content[body:], "</think>")
		if end < 0 {
			parts = append(parts, content[body:])
			break
		}
		parts = append(parts, content[body:body+end])
		pos = body + end + len("</think>")
	}
	return strings.TrimLeft(b.String(), " \t\r\n"), strings.TrimSpace(strings.Join(parts, "\n\n"))
}

const (
	charsPerToken = 4
	// Vision encoders turn a typical screenshot into roughly this many tokens.
	imageTokens = 1024
)

// EstimateTokens is a rough count for budget display and compaction.
func EstimateTokens(messages []chat.Message) int {
	total := 0
	for _, m := range messages {
		n := len(m.Content) + len(m.Reasoning)
		for _, c := range m.ToolCalls {
			n += len(c.Name) + len(c.Arguments)
		}
		total += max(1, (len(m.Role)+charsPerToken-1)/charsPerToken) + max(1, (n+charsPerToken-1)/charsPerToken) + len(m.Images)*imageTokens + 4
	}
	return total
}
