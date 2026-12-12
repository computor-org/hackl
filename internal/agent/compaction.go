package agent

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/computor-org/hackl/internal/chat"
)

// Long turns outgrow a local model's context. Older steps are then replaced
// by a checkpoint: a summary the model writes plus a deterministic ledger of
// what was observed, and the most recent steps stay whole.

const (
	CompactKeepTurns     = 8
	CompactSummaryTokens = 4096
	MaxCompactions       = 8
	compactionRatio      = 0.75
	minCompactionContext = 8192
	compactionReserve    = 12000
	compactCharsPerToken = 3
	minTranscriptChars   = 10000
	ledgerChars          = 12000
)

const compactionPrompt = "Checkpoint older context for a coding agent. " +
	"Preserve observed files, command and test evidence, findings with paths and lines, rejected hypotheses, changes, and remaining work. " +
	"Separate facts from questions. Do not invent, conclude, or use tools. " +
	"Return a concise factual checkpoint in plain text."

// CompactionThreshold is the token count that triggers compaction, or 0.
func CompactionThreshold(contextTokens int) int {
	if contextTokens < minCompactionContext {
		return 0
	}
	return int(float64(contextTokens) * compactionRatio)
}

type compaction struct {
	messages              []chat.Message
	compacted, fallback   bool
	beforeTokens, afterTk int
}

// compact returns the messages unchanged when they fit.
func compact(ctx context.Context, b chat.Backend, msgs []chat.Message, contextTokens, done int) compaction {
	before := EstimateTokens(msgs)
	threshold := CompactionThreshold(contextTokens)
	if threshold == 0 || before < threshold || done >= MaxCompactions {
		return compaction{messages: msgs, beforeTokens: before, afterTk: before}
	}
	cut := tailStart(msgs, CompactKeepTurns)
	if cut <= 2 {
		return compaction{messages: msgs, beforeTokens: before, afterTk: before}
	}
	old, tail := msgs[2:cut], msgs[cut:]
	summary, err := summarize(ctx, b, old, contextTokens)
	if err != nil {
		pruned := prune(msgs, CompactKeepTurns)
		return compaction{messages: pruned, compacted: len(pruned) != len(msgs), fallback: true, beforeTokens: before, afterTk: EstimateTokens(pruned)}
	}
	text := "CONTEXT CHECKPOINT (older events were compacted):\n\n"
	if summary == "" {
		summary = "No model-generated checkpoint was available."
	}
	text += summary
	if l := ledger(old, ledgerChars); l != "" {
		text += "\n\nDETERMINISTIC EVIDENCE LEDGER:\n" + l
	}
	out := withCheckpoint(msgs, text, tail)
	if EstimateTokens(out) >= threshold {
		out = prune(out, CompactKeepTurns)
	}
	return compaction{messages: out, compacted: true, beforeTokens: before, afterTk: EstimateTokens(out)}
}

func summarize(ctx context.Context, b chat.Backend, old []chat.Message, contextTokens int) (string, error) {
	maxChars := max(minTranscriptChars, (contextTokens-CompactSummaryTokens)*compactCharsPerToken-compactionReserve)
	transcript, _ := json.Marshal(old)
	off := false
	c, err := b.Complete(ctx, []chat.Message{
		{Role: chat.System, Content: compactionPrompt},
		{Role: chat.User, Content: "Task context remains available separately. Compact this older trajectory:\n\n" + headTail(string(transcript), maxChars)},
	}, chat.Options{MaxOutputTokens: CompactSummaryTokens, EnableThinking: &off})
	if err != nil {
		return "", err
	}
	answer, _ := SplitReasoning(c.Content)
	if answer == "" {
		answer = c.Content
	}
	return strings.TrimSpace(answer), nil
}

// tailStart is the index of the message that starts the last keep steps.
// A cut never separates tool results from the call that asked for them.
func tailStart(msgs []chat.Message, keep int) int {
	seen := 0
	for i := len(msgs) - 1; i >= 2; i-- {
		if msgs[i].Role != chat.Assistant {
			continue
		}
		if seen++; seen >= max(1, keep) {
			return i
		}
	}
	return 2
}

func withCheckpoint(msgs []chat.Message, checkpoint string, tail []chat.Message) []chat.Message {
	out := append([]chat.Message{}, msgs[:2]...)
	out = append(out, chat.Message{Role: chat.User, Content: checkpoint})
	return append(out, tail...)
}

func prune(msgs []chat.Message, keep int) []chat.Message {
	cut := tailStart(msgs, max(1, keep/2))
	if cut <= 2 {
		return msgs
	}
	return withCheckpoint(msgs, "DETERMINISTIC CONTEXT CHECKPOINT (full older events remain in this turn):\n"+ledger(msgs[2:cut], ledgerChars), msgs[cut:])
}

func ledger(msgs []chat.Message, maxChars int) string {
	var lines []string
	total := 0
	for _, m := range msgs {
		content := strings.Join(strings.Fields(m.Content), " ")
		for _, c := range m.ToolCalls {
			content = strings.TrimSpace(content + " " + c.Name + " " + c.Arguments)
		}
		if content == "" {
			continue
		}
		role := "observation"
		if m.Role == chat.Assistant {
			role = "assistant"
		}
		if len(content) > 700 {
			content = content[:700]
		}
		line := "- " + role + ": " + content
		lines = append(lines, line)
		if total += len(line) + 1; total >= maxChars {
			break
		}
	}
	return headTail(strings.Join(lines, "\n"), maxChars)
}

func headTail(v string, maxChars int) string {
	if len(v) <= maxChars {
		return v
	}
	head := maxChars * 6 / 10
	tail := max(0, maxChars-head-40)
	return v[:head] + "\n...[truncated]...\n" + v[len(v)-tail:]
}
