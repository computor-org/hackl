package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/computor-org/hackl/internal/agent"
	"github.com/computor-org/hackl/internal/term"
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
	// answer and printed: the streamed answer and how much of it is shown.
	// A review's annotation block is for editors; the terminal shows its
	// entries as file:line lines once the answer is complete.
	answer  strings.Builder
	printed int
	// Markdown draws the answer with styles when Color is on; it is made
	// for each answer, with the terminal's width at that time.
	md *term.Markdown
}

// write shows the next piece of the answer.
func (r *Renderer) write(s string) {
	if !r.Color {
		fmt.Fprint(r.Out, s)
		return
	}
	if r.md == nil {
		width := 0
		if f, ok := r.Out.(*os.File); ok {
			width = term.Columns(f)
		}
		r.md = &term.Markdown{Out: r.Out, Width: width, Color: true, Links: os.Getenv("FORCE_HYPERLINK") != "0"}
	}
	r.md.Write(s)
}

const annotationFence = "```hackl-annotations"

// visible is how much of the answer may be shown: everything before the
// annotation block, and nothing that could be its opening fence still
// arriving.
func visible(text string) int {
	if i := strings.Index(text, annotationFence); i >= 0 {
		return i
	}
	for n := min(len(text), len(annotationFence)-1); n > 0; n-- {
		if strings.HasPrefix(annotationFence, text[len(text)-n:]) {
			return len(text) - n
		}
	}
	return len(text)
}

var annotationBlock = regexp.MustCompile("```hackl-annotations\\s*([\\s\\S]*?)```")

// filePath turns a file URI into a local path; on Windows the URI path
// carries the drive letter after a slash (file:///D:/w/a.go).
func filePath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	p := u.Path
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p)
}

// annotationLines renders an answer's annotation block as file:line lines.
func annotationLines(answer, cwd string) []string {
	m := annotationBlock.FindStringSubmatch(answer)
	if m == nil {
		return nil
	}
	var notes []struct {
		URI       string `json:"uri"`
		StartLine int    `json:"startLine"`
		Severity  string `json:"severity"`
		Message   string `json:"message"`
	}
	if json.Unmarshal([]byte(m[1]), &notes) != nil {
		return []string{strings.TrimSpace(m[1])}
	}
	var out []string
	for _, n := range notes {
		path := filePath(n.URI)
		if rel, err := filepath.Rel(cwd, path); err == nil && !strings.HasPrefix(rel, "..") {
			path = rel
		}
		out = append(out, fmt.Sprintf("%s:%d %s: %s", path, n.StartLine, n.Severity, n.Message))
	}
	return out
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
			r.answer.WriteString(e.Text)
			text := r.answer.String()
			if end := visible(text); end > r.printed {
				r.write(text[r.printed:end])
				r.printed = end
			}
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
		text := r.answer.String()
		if !r.answerStarted {
			text = e.Content
		}
		cwd, _ := os.Getwd()
		notes := annotationLines(text, cwd)
		rest := text[r.printed:]
		if notes != nil {
			rest = strings.TrimSpace(text[r.printed:visible(text)])
		}
		r.write(rest)
		if r.md != nil {
			r.md.Close()
			r.md = nil
		} else if !strings.HasSuffix(text[:r.printed]+rest, "\n") && text != "" {
			fmt.Fprintln(r.Out)
		}
		for _, n := range notes {
			fmt.Fprintln(r.Out, n)
		}
		r.answer.Reset()
		r.printed, r.answerStarted = 0, false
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
