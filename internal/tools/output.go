package tools

import (
	"fmt"
	"strings"
	"sync"
)

// Command output for the model: the head shows what started, the tail holds
// the error summary that test runners and compilers print last. The middle is
// cut so a long build log cannot fill a small local context window.
const (
	OutputHeadChars = 6000
	OutputTailChars = 6000
)

// OutputBuffer keeps the head and tail of a stream. It is safe for the two
// writers of stdout and stderr.
type OutputBuffer struct {
	mu         sync.Mutex
	head, tail []byte
	dropped    int
	lines      int
	headMax    int
	tailMax    int
}

// NewOutputBuffer keeps headMax and tailMax bytes.
func NewOutputBuffer(headMax, tailMax int) *OutputBuffer {
	return &OutputBuffer{headMax: headMax, tailMax: tailMax}
}

func (b *OutputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	for _, c := range p {
		if c == '\n' {
			b.lines++
		}
	}
	if room := b.headMax - len(b.head); room > 0 {
		take := min(room, len(p))
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	b.tail = append(b.tail, p...)
	if over := len(b.tail) - b.tailMax; over > 0 {
		b.dropped += over
		b.tail = append([]byte(nil), b.tail[over:]...)
	}
	return n, nil
}

// Lines counts the output's lines, a final unterminated line included.
func (b *OutputBuffer) Lines() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	last := b.tail
	if len(last) == 0 {
		last = b.head
	}
	if len(last) > 0 && last[len(last)-1] != '\n' {
		return b.lines + 1
	}
	return b.lines
}

// String renders head and tail, with a note where the middle was cut.
func (b *OutputBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.dropped == 0 {
		return strings.ToValidUTF8(string(b.head)+string(b.tail), "�")
	}
	return strings.ToValidUTF8(fmt.Sprintf("%s\n[... %d characters cut. Rerun a narrower command (one test, -x, -q) or filter the output to see them ...]\n%s", b.head, b.dropped, b.tail), "�")
}

// CommandResultText is a command's result for the model.
func CommandResultText(exit, label string, seconds float64, out *OutputBuffer) string {
	n := out.Lines()
	plural := "s"
	if n == 1 {
		plural = ""
	}
	return strings.TrimSpace(fmt.Sprintf("%s (%s), %.1f s, %d line%s of output\n%s", exit, label, seconds, n, plural, out.String()))
}

// LineRange renders numbered lines start..end (1-based) within maxChars, and
// says where the window sits in the file. Without the total, a model that
// asked for "the file" saw lines 1-120 of a 3000-line file, asked again, got
// the same lines, and gave up.
func LineRange(lines []string, start, end, maxChars int) string {
	var out []string
	chars, last := 0, start-1
	for n := start; n <= end && n <= len(lines); n++ {
		chars += len(lines[n-1]) + 1
		if chars > maxChars {
			break
		}
		out = append(out, fmt.Sprintf("%d: %s", n, lines[n-1]))
		last = n
	}
	if last < len(lines) {
		out = append(out, fmt.Sprintf("[lines %d-%d of %d; read on with start_line=%d, or search_files for a name]", start, last, len(lines), last+1))
	}
	return strings.Join(out, "\n")
}
