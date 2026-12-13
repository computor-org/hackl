package term

import (
	"io"
	"regexp"
	"strings"
)

// Markdown renders a streamed answer. Only complete lines are drawn, since a
// terminal cannot take back what it printed; a table is held until its last
// row and display math until its closing delimiter.
type Markdown struct {
	Out   io.Writer
	Width int
	// Color turns on styles and colors. Without it the layout stays:
	// bullets, tables, math.
	Color bool
	// Links wraps link text in OSC 8 hyperlinks.
	Links bool

	partial   string
	fence     *fence
	math      []string
	mathEnd   string
	table     []string
	candidate string
	blank     bool
	started   bool
}

type fence struct {
	marker string
	lang   *language
	state  hlState
}

var (
	fenceOpen   = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})\\s*([^`\\s]*)")
	heading     = regexp.MustCompile(`^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	rule        = regexp.MustCompile(`^ {0,3}([-*_])( *[-*_]){2,} *$`)
	listItem    = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$`)
	quote       = regexp.MustCompile(`^\s{0,3}>\s?(.*)$`)
	delimiterRx = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
)

// Write takes the next piece of the answer.
func (m *Markdown) Write(s string) {
	m.partial += s
	for {
		i := strings.IndexByte(m.partial, '\n')
		if i < 0 {
			return
		}
		line := strings.TrimRight(m.partial[:i], "\r")
		m.partial = m.partial[i+1:]
		m.line(line)
	}
}

// Close draws what is left: an unfinished last line and held blocks.
func (m *Markdown) Close() {
	if m.partial != "" {
		m.line(m.partial)
		m.partial = ""
	}
	m.flushHeld()
	if m.inMath() {
		m.emitMath()
	}
	m.fence = nil
}

func (m *Markdown) inMath() bool { return m.mathEnd != "" }

func (m *Markdown) width() int {
	if m.Width < 20 {
		return 80
	}
	return m.Width
}

func (m *Markdown) emit(lines ...string) {
	for _, l := range lines {
		io.WriteString(m.Out, l+"\n")
	}
	m.blank, m.started = false, true
}

func (m *Markdown) line(l string) {
	switch {
	case m.fence != nil:
		m.codeLine(l)
		return
	case m.inMath():
		m.mathLine(l)
		return
	}
	if m.holdTable(l) {
		return
	}
	m.block(l)
}

// holdTable keeps rows back until the table ends; a row with a pipe may
// start one only if a delimiter row follows it.
func (m *Markdown) holdTable(l string) bool {
	switch {
	case len(m.table) > 0:
		if strings.Contains(l, "|") && strings.TrimSpace(l) != "" {
			m.table = append(m.table, l)
			return true
		}
		m.emit(m.renderTable(m.table)...)
		m.table = nil
	case m.candidate != "":
		if delimiterRx.MatchString(l) && strings.Contains(m.candidate+l, "|") {
			m.table = []string{m.candidate, l}
			m.candidate = ""
			return true
		}
		held := m.candidate
		m.candidate = ""
		m.block(held)
	}
	if strings.Contains(l, "|") && !fenceOpen.MatchString(l) && !strings.HasPrefix(strings.TrimSpace(l), "$$") {
		m.candidate = l
		return true
	}
	return false
}

func (m *Markdown) flushHeld() {
	if len(m.table) > 0 {
		m.emit(m.renderTable(m.table)...)
		m.table = nil
	}
	if m.candidate != "" {
		held := m.candidate
		m.candidate = ""
		m.block(held)
	}
}

// block draws one line outside code, math and tables.
func (m *Markdown) block(l string) {
	trimmed := strings.TrimSpace(l)
	if f := fenceOpen.FindStringSubmatch(l); f != nil {
		m.fence = &fence{marker: f[1], lang: languageFor(f[2])}
		if f[2] != "" && m.Color {
			m.emit(m.paint(dimStyle, "  "+f[2]))
		}
		return
	}
	if m.startMath(trimmed) {
		return
	}
	switch {
	case trimmed == "":
		if m.started && !m.blank {
			io.WriteString(m.Out, "\n")
			m.blank = true
		}
	case heading.MatchString(l):
		h := heading.FindStringSubmatch(l)
		m.emit(m.headingLines(len(h[1]), h[2])...)
	case rule.MatchString(l):
		m.emit(m.paint(dimStyle, strings.Repeat("─", min(m.width(), 80))))
	case quote.MatchString(l):
		inner := quote.FindStringSubmatch(l)[1]
		bar := m.paint(quoteStyle, "│ ")
		for _, w := range Wrap(m.paint(italicStyle, m.inline(inner)), m.width()-2) {
			m.emit(bar + w)
		}
	case listItem.MatchString(l):
		m.emit(m.listLines(listItem.FindStringSubmatch(l))...)
	default:
		indent := l[:len(l)-len(strings.TrimLeft(l, " "))]
		for _, w := range Wrap(m.inline(trimmed), m.width()-len(indent)) {
			m.emit(indent + w)
		}
	}
}

func (m *Markdown) headingLines(level int, title string) []string {
	text := m.inline(title)
	st := []style{boldStyle, headingStyle}
	switch level {
	case 1:
		st = append(st, underlineStyle)
	case 2:
	case 3:
		st = []style{boldStyle}
	default:
		st = []style{boldStyle, italicStyle}
	}
	for _, s := range st {
		text = m.paint(s, text)
	}
	return Wrap(text, m.width())
}

var bullets = []string{"•", "◦", "▪"}

func (m *Markdown) listLines(parts []string) []string {
	indent, marker, body := parts[1], parts[2], parts[3]
	level := len(strings.ReplaceAll(indent, "\t", "    ")) / 2
	if len(marker) == 1 && strings.ContainsAny(marker, "-*+") {
		marker = bullets[min(level, len(bullets)-1)]
	}
	switch {
	case strings.HasPrefix(body, "[ ] "):
		marker, body = marker+" ☐", body[4:]
	case strings.HasPrefix(body, "[x] ") || strings.HasPrefix(body, "[X] "):
		marker, body = marker+" ☑", body[4:]
	}
	prefix := strings.Repeat("  ", level) + marker + " "
	hang := strings.Repeat(" ", Width(prefix))
	lines := Wrap(m.inline(body), m.width()-Width(prefix))
	out := make([]string, len(lines))
	for i, l := range lines {
		if i == 0 {
			out[i] = strings.Repeat("  ", level) + m.paint(bulletStyle, marker) + " " + l
		} else {
			out[i] = hang + l
		}
	}
	return out
}

func (m *Markdown) codeLine(l string) {
	t := strings.TrimSpace(l)
	if strings.HasPrefix(t, m.fence.marker) && strings.Trim(t, m.fence.marker[:1]) == "" {
		m.fence = nil
		return
	}
	l = strings.ReplaceAll(l, "\t", "    ")
	if m.Color {
		l = m.fence.lang.highlight(l, &m.fence.state)
	}
	m.emit("  " + l)
}

// startMath opens a display math block at $$ or \[.
func (m *Markdown) startMath(t string) bool {
	for _, d := range [][2]string{{"$$", "$$"}, {`\[`, `\]`}} {
		if !strings.HasPrefix(t, d[0]) {
			continue
		}
		rest := t[len(d[0]):]
		m.mathEnd = d[1]
		if i := strings.Index(rest, d[1]); i >= 0 {
			m.math = []string{rest[:i]}
			m.emitMath()
			return true
		}
		m.math = []string{rest}
		return true
	}
	return false
}

func (m *Markdown) mathLine(l string) {
	if i := strings.Index(l, m.mathEnd); i >= 0 {
		m.math = append(m.math, l[:i])
		m.emitMath()
		return
	}
	m.math = append(m.math, l)
}

func (m *Markdown) emitMath() {
	src := strings.TrimSpace(strings.Join(m.math, "\n"))
	m.math, m.mathEnd = nil, ""
	if src == "" {
		return
	}
	for _, l := range DisplayMath(src) {
		m.emit("    " + m.paint(mathStyle, l))
	}
}
