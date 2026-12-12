package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/agent"
)

const (
	dim   = "\x1b[2m"
	red   = "\x1b[31m"
	cyan  = "\x1b[36m"
	reset = "\x1b[0m"
)

// Renderer prints turn events to a terminal, or NDJSON with --json.
type Renderer struct {
	JSON, Color, Thinking bool
	Out, Err              io.Writer
	mu                    sync.Mutex
	answerStarted         bool
	ErrorShown            bool
}

func (r *Renderer) paint(code, text string) string {
	if r.Color {
		return code + text + reset
	}
	return text
}

// Handle renders one event.
func (r *Renderer) Handle(e agent.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.JSON {
		if e.Type == agent.EvError {
			r.ErrorShown = true
		}
		b, _ := json.Marshal(e)
		fmt.Fprintf(r.Out, "%s\n", b)
		return
	}
	switch e.Type {
	case agent.EvDelta:
		if e.Channel == "answer" {
			r.answerStarted = true
			fmt.Fprint(r.Out, e.Text)
		} else if r.Thinking {
			fmt.Fprint(r.Err, r.paint(dim, e.Text))
		}
	case agent.EvPhase:
		fmt.Fprintln(r.Err, r.paint(dim, "· "+e.Text))
	case agent.EvToolCall:
		fmt.Fprintln(r.Err, r.paint(dim, "· "+strings.TrimSpace(e.Name+" "+firstLine(e.Args))))
	case agent.EvToolResult:
		if !e.OK {
			target := strings.TrimSpace(e.Name + " " + firstLine(e.Args))
			reason := e.Reason
			if reason == "" {
				reason = "no reason given"
			}
			fmt.Fprintln(r.Err, r.paint(red, "· "+target+" failed: "+reason))
		}
	case agent.EvDone:
		if r.answerStarted && !strings.HasSuffix(e.Content, "\n") {
			fmt.Fprintln(r.Out)
		}
		if !r.answerStarted && e.Content != "" {
			fmt.Fprintln(r.Out, e.Content)
		}
	case agent.EvError:
		r.ErrorShown = true
		fmt.Fprintln(r.Err, r.paint(red, "error: "+e.Message))
	}
}

func firstLine(s string) string {
	line := strings.SplitN(s, "\n", 2)[0]
	if len(line) > 160 {
		return line[:157] + "..."
	}
	return line
}

// StatusLine names the mode and model.
func StatusLine(mode, model string, color bool) string {
	text := fmt.Sprintf("hackl (%s · %s)", mode, model)
	if color {
		return cyan + text + reset
	}
	return text
}
