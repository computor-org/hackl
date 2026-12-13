package term

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const reset = "\x1b[0m"

// style is an SGR on and off pair. Each style has its own off code, so
// styles nest without resetting each other.
type style struct{ on, off string }

// Only the 16 ANSI colors, which follow the terminal's theme; blue and
// yellow are left out, since they are hard to read on many backgrounds.
var (
	boldStyle      = style{"\x1b[1m", "\x1b[22m"}
	dimStyle       = style{"\x1b[2m", "\x1b[22m"}
	italicStyle    = style{"\x1b[3m", "\x1b[23m"}
	underlineStyle = style{"\x1b[4m", "\x1b[24m"}
	strikeStyle    = style{"\x1b[9m", "\x1b[29m"}
	headingStyle   = style{"\x1b[35m", "\x1b[39m"}
	codeStyle      = style{"\x1b[36m", "\x1b[39m"}
	bulletStyle    = style{"\x1b[36m", "\x1b[39m"}
	quoteStyle     = style{"\x1b[32m", "\x1b[39m"}
	mathStyle      = style{"\x1b[35m", "\x1b[39m"}
	keywordStyle   = style{"\x1b[35m", "\x1b[39m"}
	stringStyle    = style{"\x1b[32m", "\x1b[39m"}
	numberStyle    = style{"\x1b[36m", "\x1b[39m"}
	commentStyle   = style{"\x1b[90m", "\x1b[39m"}
	addedStyle     = style{"\x1b[32m", "\x1b[39m"}
	removedStyle   = style{"\x1b[31m", "\x1b[39m"}
)

// paint styles text; an inner off code of the same style turns it back on,
// so a bold word in a bold heading keeps the heading bold.
func (m *Markdown) paint(s style, text string) string {
	if !m.Color || text == "" {
		return text
	}
	return s.on + strings.ReplaceAll(text, s.off, s.off+s.on) + s.off
}

// inline renders emphasis, code, links and math in one line.
func (m *Markdown) inline(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if n, out := m.span(s, i); n > 0 {
			b.WriteString(out)
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += size
	}
	return b.String()
}

// span renders the construct starting at i and returns its length, or 0.
func (m *Markdown) span(s string, i int) (int, string) {
	switch c := s[i]; c {
	case '\\':
		if i+1 < len(s) {
			switch s[i+1] {
			case '(':
				return m.delimitedMath(s, i, `\(`, `\)`)
			case '[':
				return m.delimitedMath(s, i, `\[`, `\]`)
			}
			if strings.IndexByte("\\`*_{}[]()#+-.!|~<>$", s[i+1]) >= 0 {
				return 2, s[i+1 : i+2]
			}
		}
	case '`':
		return m.codeSpan(s, i)
	case '$':
		return m.dollarMath(s, i)
	case '*', '_':
		return m.emphasis(s, i, c)
	case '~':
		if strings.HasPrefix(s[i:], "~~") {
			if end := strings.Index(s[i+2:], "~~"); end > 0 {
				return end + 4, m.paint(strikeStyle, m.inline(s[i+2:i+2+end]))
			}
		}
	case '[', '!':
		return m.link(s, i)
	case '<':
		if end := strings.IndexByte(s[i:], '>'); end > 0 {
			url := s[i+1 : i+end]
			if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
				return end + 1, m.hyperlink(url, url)
			}
		}
	}
	return 0, ""
}

func (m *Markdown) codeSpan(s string, i int) (int, string) {
	n := 0
	for i+n < len(s) && s[i+n] == '`' {
		n++
	}
	ticks := s[i : i+n]
	for j := i + n; j < len(s); {
		k := strings.Index(s[j:], ticks)
		if k < 0 {
			break
		}
		end := j + k
		if end+n < len(s) && s[end+n] == '`' {
			j = end + n + 1
			continue
		}
		code := s[i+n : end]
		if len(code) > 1 && code[0] == ' ' && code[len(code)-1] == ' ' {
			code = code[1 : len(code)-1]
		}
		return end + n - i, m.paint(codeStyle, code)
	}
	return n, ticks
}

// dollarMath follows Pandoc's rule, so prices stay text: the opening $ has
// no space after it, the closing one no space before it and no digit after.
func (m *Markdown) dollarMath(s string, i int) (int, string) {
	if strings.HasPrefix(s[i:], "$$") {
		if end := strings.Index(s[i+2:], "$$"); end > 0 {
			return end + 4, m.paint(mathStyle, Math(s[i+2:i+2+end]))
		}
		return 0, ""
	}
	if i+1 >= len(s) || s[i+1] == ' ' || (i > 0 && isWordByte(s[i-1])) {
		return 0, ""
	}
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '$':
			if s[j-1] == ' ' || (j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9') {
				return 0, ""
			}
			return j + 1 - i, m.paint(mathStyle, Math(s[i+1:j]))
		}
	}
	return 0, ""
}

func (m *Markdown) delimitedMath(s string, i int, open, close string) (int, string) {
	end := strings.Index(s[i+len(open):], close)
	if end < 0 {
		return 0, ""
	}
	return end + len(open) + len(close), m.paint(mathStyle, Math(s[i+len(open):i+len(open)+end]))
}

// emphasis renders *em*, **strong** and ***both***. Underscores only count
// at word edges, so snake_case stays as it is.
func (m *Markdown) emphasis(s string, i int, c byte) (int, string) {
	n := 0
	for i+n < len(s) && s[i+n] == c && n < 3 {
		n++
	}
	run := s[i : i+n]
	if i+n >= len(s) || s[i+n] == ' ' || (c == '_' && i > 0 && isWordByte(s[i-1])) {
		return 0, ""
	}
	for j := i + n + 1; j <= len(s)-n; j++ {
		if s[j:j+n] != run || s[j-1] == ' ' || s[j-1] == '\\' {
			continue
		}
		if j+n < len(s) && (s[j+n] == c || (c == '_' && isWordByte(s[j+n]))) {
			continue
		}
		inner := m.inline(s[i+n : j])
		switch n {
		case 1:
			inner = m.paint(italicStyle, inner)
		case 2:
			inner = m.paint(boldStyle, inner)
		default:
			inner = m.paint(boldStyle, m.paint(italicStyle, inner))
		}
		return j + n - i, inner
	}
	return 0, ""
}

func (m *Markdown) link(s string, i int) (int, string) {
	image := s[i] == '!'
	start := i
	if image {
		if i+1 >= len(s) || s[i+1] != '[' {
			return 0, ""
		}
		i++
	}
	close := matching(s, i, '[', ']')
	if close < 0 || close+1 >= len(s) || s[close+1] != '(' {
		return 0, ""
	}
	end := matching(s, close+1, '(', ')')
	if end < 0 {
		return 0, ""
	}
	label, url := s[i+1:close], strings.TrimSpace(s[close+2:end])
	if sp := strings.IndexByte(url, ' '); sp > 0 {
		url = url[:sp]
	}
	if image {
		return end + 1 - start, m.paint(dimStyle, "[image: "+label+"]")
	}
	return end + 1 - start, m.hyperlink(m.inline(label), url)
}

// hyperlink underlines the text, makes it clickable with OSC 8 and shows the
// address after it unless the text is the address.
func (m *Markdown) hyperlink(label, url string) string {
	text := m.paint(underlineStyle, label)
	if m.Links && m.Color {
		text = "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\"
	}
	if label != url {
		text += " " + m.paint(dimStyle, "("+url+")")
	}
	return text
}

func matching(s string, i int, open, close byte) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case open:
			depth++
		case close:
			if depth--; depth == 0 {
				return j
			}
		}
	}
	return -1
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c))
}
