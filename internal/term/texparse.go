package term

import (
	"strings"
	"unicode"
)

// Operators that take their limits above and below in display math.
var bigOps = map[string]bool{"sum": true, "prod": true, "coprod": true, "bigcup": true, "bigcap": true,
	"lim": true, "max": true, "min": true, "sup": true, "inf": true, "bigoplus": true, "bigotimes": true}

var bigOpGlyph = map[string]string{"coprod": "∐", "bigcup": "⋃", "bigcap": "⋂", "bigoplus": "⨁", "bigotimes": "⨂"}

// Math renders inline TeX as one line of Unicode.
func Math(s string) string {
	p := &texParser{src: []rune(s)}
	return strings.TrimSpace(p.sequence(false).flat())
}

// DisplayMath renders TeX on as many lines as fractions, limits and
// matrices need.
func DisplayMath(s string) []string {
	var out []string
	for _, row := range splitTop(s, `\\`) {
		p := &texParser{src: []rune(strings.Join(splitTop(row, "&"), " ")), display: true}
		b := p.sequence(false)
		out = append(out, b.lines...)
	}
	return out
}

type texParser struct {
	src     []rune
	i       int
	display bool
}

func (p *texParser) peek(s string) bool {
	return strings.HasPrefix(string(p.src[p.i:min(len(p.src), p.i+len(s))]), s)
}

// sequence parses atoms up to the end, a closing brace (inGroup) or \right.
func (p *texParser) sequence(inGroup bool) box {
	var atoms []box
	for p.i < len(p.src) {
		c := p.src[p.i]
		switch {
		case c == '}' && inGroup:
			p.i++
			return hjoin(atoms...)
		case p.peek(`\right`):
			return hjoin(atoms...)
		case c == '^' || c == '_':
			base := text("")
			if n := len(atoms); n > 0 {
				base, atoms = atoms[n-1], atoms[:n-1]
			}
			atoms = append(atoms, p.attachScripts(base))
		case c == ' ' || c == '\n' || c == '\t':
			for p.i < len(p.src) && unicode.IsSpace(p.src[p.i]) {
				p.i++
			}
			if len(atoms) > 0 && p.i < len(p.src) {
				atoms = appendAtom(atoms, text(" "))
			}
		default:
			atoms = appendAtom(atoms, p.atom())
		}
	}
	return hjoin(atoms...)
}

// appendAtom merges neighbouring spaces, so "a \\, b" keeps one space.
func appendAtom(atoms []box, b box) []box {
	if n := len(atoms); n > 0 && isSpace(b) && isSpace(atoms[n-1]) {
		if b.width() > atoms[n-1].width() {
			atoms[n-1] = b
		}
		return atoms
	}
	return append(atoms, b)
}

func isSpace(b box) bool {
	return len(b.lines) == 1 && b.lines[0] != "" && strings.TrimSpace(b.lines[0]) == ""
}

// atom parses one character, group or command.
func (p *texParser) atom() box {
	c := p.src[p.i]
	switch c {
	case '{':
		p.i++
		return p.sequence(true)
	case '\\':
		return p.command()
	case '~':
		p.i++
		return text(" ")
	case '&':
		p.i++
		return text("  ")
	}
	p.i++
	return text(string(c))
}

// argument parses the next group or single atom.
func (p *texParser) argument() box {
	for p.i < len(p.src) && p.src[p.i] == ' ' {
		p.i++
	}
	if p.i >= len(p.src) {
		return text("")
	}
	return p.atom()
}

// rawArgument returns the next brace group as source text.
func (p *texParser) rawArgument() string {
	for p.i < len(p.src) && p.src[p.i] == ' ' {
		p.i++
	}
	if p.i >= len(p.src) || p.src[p.i] != '{' {
		if p.i < len(p.src) {
			p.i++
			return string(p.src[p.i-1])
		}
		return ""
	}
	depth, start := 0, p.i+1
	for ; p.i < len(p.src); p.i++ {
		switch p.src[p.i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				p.i++
				return string(p.src[start : p.i-1])
			}
		}
	}
	return string(p.src[start:])
}

func (p *texParser) attachScripts(base box) box {
	var sup, sub box
	for p.i < len(p.src) && (p.src[p.i] == '^' || p.src[p.i] == '_') {
		mark := p.src[p.i]
		p.i++
		arg := p.argument()
		if mark == '^' {
			sup = arg
		} else {
			sub = arg
		}
		for p.i < len(p.src) && p.src[p.i] == ' ' && p.i+1 < len(p.src) && (p.src[p.i+1] == '^' || p.src[p.i+1] == '_') {
			p.i++
		}
	}
	if base.op && p.display {
		return withLimits(base, sup, sub)
	}
	if s, ok := unicodeScripts(sup, sub); ok {
		return hjoin(base, text(s))
	}
	if p.display {
		return scripts(base, sup, sub)
	}
	out := base.flat()
	if sub.width() > 0 {
		out += "_" + wrap(sub.flat())
	}
	if sup.width() > 0 {
		out += "^" + wrap(sup.flat())
	}
	return text(out)
}

// unicodeScripts writes scripts with Unicode sub- and superscript letters
// when every character has one.
func unicodeScripts(sup, sub box) (string, bool) {
	var b strings.Builder
	for _, part := range []struct {
		b box
		m map[rune]rune
	}{{sub, subscripts}, {sup, superscripts}} {
		if part.b.width() == 0 {
			continue
		}
		if len(part.b.lines) > 1 {
			return "", false
		}
		for _, r := range part.b.lines[0] {
			t, ok := part.m[r]
			if !ok {
				return "", false
			}
			b.WriteRune(t)
		}
	}
	return b.String(), true
}

func (p *texParser) command() box {
	p.i++ // backslash
	start := p.i
	for p.i < len(p.src) && unicode.IsLetter(p.src[p.i]) {
		p.i++
	}
	if p.i == start && p.i < len(p.src) {
		p.i++
	}
	name := string(p.src[start:p.i])
	switch {
	case name == "frac" || name == "dfrac" || name == "tfrac" || name == "binom":
		num, den := p.argument(), p.argument()
		if name == "binom" {
			if p.display {
				g := vstack(len(num.lines), num, den)
				return hjoin(delimiter("(", len(g.lines), g.base), g, delimiter(")", len(g.lines), g.base))
			}
			return text("C(" + num.flat() + ", " + den.flat() + ")")
		}
		if p.display && name != "tfrac" {
			return fraction(num, den)
		}
		return text(wrap(num.flat()) + "/" + wrap(den.flat()))
	case name == "sqrt":
		index := ""
		if p.i < len(p.src) && p.src[p.i] == '[' {
			end := strings.IndexRune(string(p.src[p.i:]), ']')
			if end > 0 {
				index = string(p.src[p.i+1 : p.i+end])
				p.i += end + 1
			}
		}
		arg := p.argument()
		root := "√"
		if s, ok := unicodeScripts(text(index), text("")); ok && index != "" {
			root = s + "√"
		}
		if p.display && len(arg.lines) > 1 {
			return radical(arg)
		}
		return text(root + wrap(arg.flat()))
	case texText[name]:
		raw := p.rawArgument()
		if name == "text" || name == "textbf" || name == "textit" || name == "emph" {
			return text(raw)
		}
		inner := (&texParser{src: []rune(raw), display: p.display}).sequence(false)
		if name == "mathbb" {
			return text(mapRunes(inner.flat(), blackboard))
		}
		return inner
	case texAccents[name] != "":
		arg := p.argument().flat()
		if len([]rune(arg)) == 1 {
			return text(arg + texAccents[name])
		}
		return text(name + "(" + arg + ")")
	case name == "left":
		return p.leftRight()
	case name == "begin":
		return p.environment(p.rawArgument())
	case name == "end":
		p.rawArgument()
		return text("")
	case bigOps[name]:
		glyph := texSymbols[name]
		if g, ok := bigOpGlyph[name]; ok {
			glyph = g
		}
		return box{lines: []string{glyph}, op: true}
	}
	if s, ok := texSymbols[name]; ok {
		return text(s)
	}
	return text(`\` + name)
}

// leftRight parses \left( … \right) with brackets as tall as the content.
func (p *texParser) leftRight() box {
	open := p.delimiterToken()
	inner := p.sequence(false)
	close := ""
	if p.peek(`\right`) {
		p.i += len(`\right`)
		close = p.delimiterToken()
	}
	h := len(inner.lines)
	return hjoin(delimiter(open, h, inner.base), inner, delimiter(close, h, inner.base))
}

func (p *texParser) delimiterToken() string {
	for p.i < len(p.src) && p.src[p.i] == ' ' {
		p.i++
	}
	if p.i >= len(p.src) {
		return ""
	}
	if p.src[p.i] == '\\' {
		b := p.command()
		return b.flat()
	}
	p.i++
	return string(p.src[p.i-1])
}

var matrixDelims = map[string][2]string{
	"pmatrix": {"(", ")"}, "bmatrix": {"[", "]"}, "Bmatrix": {"{", "}"},
	"vmatrix": {"|", "|"}, "Vmatrix": {"‖", "‖"}, "cases": {"{", ""},
}

// environment renders matrices, cases and aligned equations from the source
// up to the matching \end.
func (p *texParser) environment(name string) box {
	body := p.environmentBody(name)
	if name == "array" {
		body = strings.TrimSpace(body)
		if strings.HasPrefix(body, "{") {
			sub := &texParser{src: []rune(body)}
			sub.rawArgument()
			body = string(sub.src[sub.i:])
		}
	}
	var rows [][]box
	for _, row := range splitTop(body, `\\`) {
		if strings.TrimSpace(row) == "" {
			continue
		}
		var cells []box
		for _, cell := range splitTop(row, "&") {
			cells = append(cells, (&texParser{src: []rune(strings.TrimSpace(cell)), display: p.display}).sequence(false))
		}
		rows = append(rows, cells)
	}
	if !p.display {
		var parts []string
		for _, r := range rows {
			var cells []string
			for _, c := range r {
				cells = append(cells, c.flat())
			}
			parts = append(parts, strings.Join(cells, " "))
		}
		d := matrixDelims[name]
		return text(d[0] + strings.Join(parts, "; ") + d[1])
	}
	align, gap := byte('c'), "  "
	if name == "cases" || strings.HasPrefix(name, "align") || name == "split" || name == "gathered" {
		align = 'l'
	}
	if name == "cases" {
		gap = "    "
	}
	g := grid(rows, gap, align)
	d := matrixDelims[name]
	h := len(g.lines)
	return hjoin(delimiter(d[0], h, g.base), text(" "), g, text(" "), delimiter(d[1], h, g.base))
}

func (p *texParser) environmentBody(name string) string {
	rest := string(p.src[p.i:])
	open, end := `\begin{`+name+`}`, `\end{`+name+`}`
	depth, pos := 1, 0
	for {
		e := strings.Index(rest[pos:], end)
		if e < 0 {
			p.i = len(p.src)
			return rest
		}
		if o := strings.Index(rest[pos:], open); o >= 0 && o < e {
			depth++
			pos += o + len(open)
			continue
		}
		if depth--; depth == 0 {
			body := rest[:pos+e]
			p.i += len([]rune(rest[:pos+e+len(end)]))
			return body
		}
		pos += e + len(end)
	}
}

// splitTop splits s at sep outside braces and environments.
func splitTop(s, sep string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && strings.HasPrefix(s[i:], `\begin`):
			depth++
		case s[i] == '\\' && strings.HasPrefix(s[i:], `\end`):
			depth--
		case s[i] == '{':
			depth++
		case s[i] == '}':
			depth--
		case depth == 0 && strings.HasPrefix(s[i:], sep) && (sep != "&" || i == 0 || s[i-1] != '\\'):
			out = append(out, s[start:i])
			start = i + len(sep)
			i += len(sep) - 1
			continue
		}
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
	}
	return append(out, s[start:])
}

func mapRunes(s string, m map[rune]string) string {
	var b strings.Builder
	for _, r := range s {
		if t, ok := m[r]; ok {
			b.WriteString(t)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// wrap adds parentheses around a fraction part or root of more than one term.
func wrap(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return strings.ContainsRune(" +-−·×/=", r) }) < 0 {
		return s
	}
	return "(" + s + ")"
}
