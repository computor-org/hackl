// Package term renders model answers for a terminal: Markdown with colors,
// tables, highlighted code and math.
package term

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Width is the number of columns s takes in a terminal, without escape
// sequences.
func Width(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		n += runeWidth(r)
		i += size
	}
	return n
}

// skipEscape returns the index after the CSI or OSC sequence at i.
func skipEscape(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		for j := i + 2; j < len(s); j++ {
			if s[j] >= 0x40 && s[j] <= 0x7e {
				return j + 1
			}
		}
	case ']':
		for j := i + 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
		}
	default:
		return i + 2
	}
	return len(s)
}

// runeWidth knows the wide and zero-width ranges that matter in answers:
// CJK, Hangul, full-width forms and emoji take two columns, combining marks
// none.
func runeWidth(r rune) int {
	switch {
	case r == 0 || r == 0x200b || r == 0x200d || r == 0xfe0f:
		return 0
	case r < 0x300:
		return 1
	case unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r):
		return 0
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0x303e, r >= 0x3041 && r <= 0x33ff,
		r >= 0x3400 && r <= 0x4dbf, r >= 0x4e00 && r <= 0x9fff, r >= 0xa000 && r <= 0xa4cf,
		r >= 0xac00 && r <= 0xd7a3, r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe4f,
		r >= 0xff00 && r <= 0xff60, r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1f64f,
		r >= 0x1f900 && r <= 0x1f9ff, r >= 0x1fa70 && r <= 0x1faff, r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

// Wrap breaks styled text into lines of at most width columns at spaces,
// and carries the active styles over to each new line.
func Wrap(s string, width int) []string {
	if width < 1 || Width(s) <= width {
		return []string{s}
	}
	var lines []string
	var line strings.Builder
	var active []string
	pending := ""
	lineWidth := 0
	flush := func() {
		text := strings.TrimRight(line.String(), " ")
		if len(active) > 0 {
			text += reset
		}
		lines = append(lines, text)
		line.Reset()
		line.WriteString(strings.Join(active, ""))
		lineWidth = 0
	}
	for _, tok := range tokens(s) {
		if tok[0] == 0x1b {
			// A style that opens waits for its first word, so it starts on
			// the new line after a break; one that closes applies at once.
			if opens(tok) || pending != "" {
				pending += tok
			} else {
				line.WriteString(tok)
				active = trackAll(active, tok)
			}
			continue
		}
		if tok == " " {
			if lineWidth > 0 && lineWidth < width {
				line.WriteString(tok)
				lineWidth++
			}
			continue
		}
		w := Width(tok)
		if lineWidth > 0 && lineWidth+w > width {
			flush()
		}
		line.WriteString(pending)
		active = trackAll(active, pending)
		pending = ""
		for w > width-lineWidth && lineWidth+w > width {
			head, rest := cut(tok, width-lineWidth)
			line.WriteString(head)
			flush()
			tok, w = rest, Width(rest)
		}
		line.WriteString(tok)
		lineWidth += w
	}
	line.WriteString(pending)
	if lineWidth > 0 || len(lines) == 0 {
		lines = append(lines, line.String())
	}
	return lines
}

// tokens splits s into escape sequences, single spaces and words.
func tokens(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); {
		switch {
		case s[i] == 0x1b:
			if start < i {
				out = append(out, s[start:i])
			}
			j := skipEscape(s, i)
			out = append(out, s[i:j])
			i, start = j, j
		case s[i] == ' ':
			if start < i {
				out = append(out, s[start:i])
			}
			out = append(out, " ")
			i++
			start = i
		default:
			i++
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// opens reports an escape that starts a style or a hyperlink.
func opens(code string) bool {
	if strings.HasPrefix(code, "\x1b]8;;") {
		return len(code) > len("\x1b]8;;\x1b\\")
	}
	if !strings.HasPrefix(code, "\x1b[") || !strings.HasSuffix(code, "m") {
		return false
	}
	param := code[2 : len(code)-1]
	_, off := offCodes[param]
	return param != "" && param != "0" && !off
}

// offCodes says which on codes an off code ends.
var offCodes = map[string]string{"22": "12", "23": "3", "24": "4", "29": "9", "39": "3x9x"}

// trackAll returns the SGR codes still active after the escapes in seq.
// Hyperlinks are not carried over.
func trackAll(active []string, seq string) []string {
	for i := 0; i < len(seq); {
		j := skipEscape(seq, i)
		code := seq[i:j]
		i = j
		if !strings.HasPrefix(code, "\x1b[") || !strings.HasSuffix(code, "m") {
			continue
		}
		param := code[2 : len(code)-1]
		if param == "" || param == "0" {
			active = nil
			continue
		}
		ends, isOff := offCodes[param]
		if !isOff {
			active = append(active, code)
			continue
		}
		kept := active[:0:0]
		for _, a := range active {
			p := a[2 : len(a)-1]
			stop := strings.Contains(ends, p) && len(p) == 1 ||
				ends == "3x9x" && len(p) == 2 && (p[0] == '3' || p[0] == '9')
			if !stop {
				kept = append(kept, a)
			}
		}
		active = kept
	}
	return active
}

// cut splits a word that is wider than a line.
func cut(s string, width int) (string, string) {
	if width < 1 {
		width = 1
	}
	n := 0
	for i, r := range s {
		w := runeWidth(r)
		if n+w > width {
			return s[:i], s[i:]
		}
		n += w
	}
	return s, ""
}

// Pad fills s with spaces to width columns, aligned left, right or center.
func Pad(s string, width int, align byte) string {
	gap := width - Width(s)
	if gap <= 0 {
		return s
	}
	switch align {
	case 'r':
		return strings.Repeat(" ", gap) + s
	case 'c':
		return strings.Repeat(" ", gap/2) + s + strings.Repeat(" ", gap-gap/2)
	}
	return s + strings.Repeat(" ", gap)
}
