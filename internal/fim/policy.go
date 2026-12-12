// Package fim is inline autocomplete: what to ask a fill-in-the-middle model
// and what to show of its answer. The rules follow the common practice of
// Copilot, Continue, Tabby and twinny: single lines in the middle of code,
// whole blocks after a block opener or on an empty line, and nothing in the
// middle of a line that already continues.
package fim

import (
	"regexp"
	"strings"
)

// Mode says how much to suggest.
type Mode int

const (
	Skip Mode = iota
	Single
	Multi
)

// Prefix lines start at a multiple of this, so the prompt head stays
// byte-identical while the cursor moves and llama.cpp reuses its cache.
const (
	prefixAnchorLines = 32
	prefixMinLines    = 64
	prefixMaxChars    = 6000
	suffixLines       = 48
	suffixMaxChars    = 2000
	maxBlockLines     = 16
)

// Window is the text before and after the cursor.
type Window struct{ Prefix, Suffix string }

// MakeWindow cuts the window from lines; character is a byte offset.
func MakeWindow(lines []string, line, character int) Window {
	slice := func(from, to int) []string {
		to = min(to, len(lines))
		if from >= to {
			return nil
		}
		return lines[from:to]
	}
	start := max(0, (line-prefixMinLines)/prefixAnchorLines*prefixAnchorLines)
	current := ""
	if line < len(lines) {
		current = lines[line]
	}
	character = min(character, len(current))
	prefixOf := func(from int) string {
		return strings.Join(append(append([]string(nil), slice(from, line)...), current[:character]), "\n")
	}
	prefix := prefixOf(start)
	// Whole anchor blocks are dropped, never single characters.
	for len(prefix) > prefixMaxChars && start+prefixAnchorLines < line {
		start += prefixAnchorLines
		prefix = prefixOf(start)
	}
	if len(prefix) > prefixMaxChars {
		prefix = prefix[len(prefix)-prefixMaxChars:]
	}
	after := append([]string{current[character:]}, slice(line+1, line+1+suffixLines)...)
	suffix := strings.Join(after, "\n")
	for len(suffix) > suffixMaxChars && len(after) > 1 {
		after = after[:len(after)-1]
		suffix = strings.Join(after, "\n")
	}
	return Window{prefix, suffix}
}

var (
	closersOnly = regexp.MustCompile(`^[\s)\]}>"'` + "`" + `;,.]*$`)
	blockOpener = regexp.MustCompile(`(?:[{(\[:]|=>|\bdo|\bthen|\belse)\s*$`)
	commentLine = regexp.MustCompile(`^\s*(?://|#|\*|/\*|--|%|!)`)
)

// ChooseMode: text after the cursor that is more than closing brackets is
// code being edited, where a suggestion mostly duplicates it.
func ChooseMode(linePrefix, lineSuffix, setting string) Mode {
	if !closersOnly.MatchString(lineSuffix) {
		return Skip
	}
	switch setting {
	case "always":
		return Multi
	case "off":
		return Single
	}
	if commentLine.MatchString(linePrefix) {
		return Single
	}
	// Inside round or square brackets the line closes, such as sum(|), the
	// suggestion is the argument on this line. Between braces an editor
	// closed, such as f() {|}, it is the block.
	if strings.TrimSpace(lineSuffix) != "" && strings.TrimSpace(linePrefix) != "" && !strings.HasSuffix(strings.TrimSpace(linePrefix), "{") {
		return Single
	}
	if strings.TrimSpace(linePrefix) == "" || blockOpener.MatchString(linePrefix) {
		return Multi
	}
	return Single
}

// StopsAtNewline: the server may stop at the first line break, except where
// the answer starts on the next line.
func StopsAtNewline(m Mode, linePrefix string) bool {
	return m == Single && !blockOpener.MatchString(linePrefix) && depth(linePrefix) <= 0
}

// depth counts the brackets a text leaves open.
func depth(text string) int {
	d := 0
	for _, r := range text {
		switch r {
		case '(', '[', '{':
			d++
		case ')', ']', '}':
			d--
		}
	}
	return d
}

// foldedLimit bounds the lines joined into one suggestion.
const foldedLimit = 12

// folded joins a first line that opens brackets with the lines that close
// them: models format an argument over several lines, while a suggestion in
// the middle of a line must stay on it. complete: the brackets closed.
func folded(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	out, d := lines[0], depth(lines[0])
	if d <= 0 {
		return out, len(lines) > 1
	}
	for _, l := range lines[1:min(len(lines), foldedLimit)] {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if !strings.HasSuffix(out, "(") && !strings.HasSuffix(out, "[") && !strings.HasSuffix(out, "{") && !strings.ContainsAny(t[:1], ")]},") {
			out += " "
		}
		out += t
		if d += depth(t); d <= 0 {
			return out, true
		}
	}
	return out, len(lines) >= foldedLimit
}

var word = regexp.MustCompile(`[\p{L}\p{N}_]`)

// Shape is what a completion is cut against.
type Shape struct {
	LinePrefix string
	// PreviousLine is the last non-empty line before the cursor line: on an
	// empty line after a block opener the suggestion is that block's body.
	PreviousLine string
	Suffix       string
	Mode         Mode
}

// ShapeCompletion cuts a raw completion to one line, or one block that ends
// where its indentation, a closing line or a return ends it, without lines
// the document already has. ended: the model stopped by itself. Chat models
// with FIM tokens often never do and ramble on, so a block that did not end
// by its structure shrinks to one line.
func ShapeCompletion(raw string, s Shape, ended bool) string {
	text := withoutRepeatedIndent(strings.ReplaceAll(raw, "\r\n", "\n"), s.LinePrefix)
	shaped := singleLine(text, s.LinePrefix)
	if s.Mode == Multi {
		b, done, _ := block(text, s, true)
		if ended || done {
			shaped = b
		}
	}
	return dropEchoes(trimTrailingBlank(shaped), s.Suffix)
}

var completeLine = regexp.MustCompile(`\S[^\n]*\n`)

// IsFinal reports that more tokens cannot change what ShapeCompletion shows,
// so a stream can stop. patience bounds the statements awaited for a
// structural end.
func IsFinal(raw string, s Shape, patience int) bool {
	text := withoutRepeatedIndent(strings.ReplaceAll(raw, "\r\n", "\n"), s.LinePrefix)
	if s.Mode == Single {
		if strings.TrimSpace(s.LinePrefix) != "" {
			_, complete := folded(midLine(withoutEcho(text, s.LinePrefix), s.LinePrefix))
			return complete
		}
		return completeLine.MatchString(text)
	}
	_, done, n := block(text, s, false)
	return done || n > patience
}

// withoutRepeatedIndent: on an indented empty line the model writes the
// indentation again.
func withoutRepeatedIndent(text, linePrefix string) string {
	if strings.TrimSpace(linePrefix) != "" || linePrefix == "" {
		return text
	}
	lead := len(text) - len(strings.TrimLeft(text, " \t"))
	return text[min(lead, len(linePrefix)):]
}

func singleLine(text, linePrefix string) string {
	// After a block opener the answer starts on the next line: show that one.
	if strings.HasPrefix(text, "\n") && blockOpener.MatchString(linePrefix) {
		for _, l := range strings.Split(text[1:], "\n") {
			if strings.TrimSpace(l) != "" {
				return "\n" + l
			}
		}
		return ""
	}
	if strings.TrimSpace(linePrefix) != "" {
		line, _ := folded(midLine(withoutEcho(text, linePrefix), linePrefix))
		// A bracket or a comma alone is no suggestion.
		if !word.MatchString(line) {
			return ""
		}
		return line
	}
	return strings.SplitN(text, "\n", 2)[0]
}

// withoutEcho drops the text before the cursor when the model writes the
// whole line again, as Qwen4 does: "area = " gets "area = math.pi * r * r".
func withoutEcho(text, linePrefix string) string {
	lead := strings.TrimSpace(linePrefix)
	rest := strings.TrimLeft(text, " \t")
	if lead == "" || !strings.HasPrefix(rest, lead) {
		return text
	}
	return rest[len(lead):]
}

// midLine drops the whitespace a model puts before a suggestion in the
// middle of a line: the text before the cursor already set the spacing,
// so at most one space stays after a word.
func midLine(text, linePrefix string) string {
	rest := strings.TrimLeft(text, " \t")
	if rest == text || strings.HasPrefix(rest, "\n") {
		return text
	}
	last := linePrefix[len(linePrefix)-1]
	if last == ' ' || last == '\t' || strings.ContainsRune("([{", rune(last)) {
		return rest
	}
	return " " + rest
}

var (
	endsBlock   = regexp.MustCompile(`^\s*(?:return|raise|throw|break|continue|exit|stop)\b`)
	closingLine = regexp.MustCompile(`^\s*(?:[)\]}]|end\b)`)
	continues   = regexp.MustCompile(`^\s*(?:else\b|elif\b|except\b|finally\b|catch\b|case\b|default\b|}\s*(?:else|catch|finally)\b)`)
)

func indentOf(line string) int {
	lead := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	return len(strings.ReplaceAll(lead, "\t", "    "))
}

// block keeps the lines of one block. final: the text is the whole answer,
// so its last line is complete too.
func block(text string, s Shape, final bool) (string, bool, int) {
	lines := strings.Split(text, "\n")
	complete := len(lines)
	if !final {
		complete--
	}
	kept := []string{lines[0]}
	statements := 1
	finish := func(done bool) (string, bool, int) { return strings.Join(kept, "\n"), done, statements }
	blankLine := strings.TrimSpace(s.LinePrefix) == ""
	bodyOfPrevious := blankLine && blockOpener.MatchString(s.PreviousLine)
	firstLineIndent := -1
	if blankLine && strings.TrimSpace(lines[0]) != "" {
		firstLineIndent = len(s.LinePrefix) + indentOf(lines[0])
	}
	current := indentOf(s.LinePrefix)
	switch {
	case bodyOfPrevious:
		current = indentOf(s.PreviousLine)
	case blankLine && firstLineIndent >= 0:
		current = firstLineIndent
	case blankLine:
		current = len(s.LinePrefix)
	}
	opens := bodyOfPrevious || blockOpener.MatchString(s.LinePrefix) || blockOpener.MatchString(s.LinePrefix+lines[0])
	firstBody := -1
	if bodyOfPrevious {
		firstBody = firstLineIndent
	} else {
		for _, l := range lines[1:max(1, complete)] {
			if strings.TrimSpace(l) != "" {
				firstBody = indentOf(l)
				break
			}
		}
	}
	bodyIndent := current
	if opens {
		bodyIndent = max(max(firstBody, 0), current+1)
	}
	if strings.TrimSpace(lines[0]) == "" && !opens && complete > 0 {
		return "", true, 0
	}
	blanks := 0
	returned := endsBlock.MatchString(s.LinePrefix+lines[0]) && (bodyOfPrevious || !opens)
	for i := 1; i < complete; i++ {
		l := lines[i]
		if len(kept) >= maxBlockLines {
			return finish(true)
		}
		if strings.TrimSpace(l) == "" {
			if blanks++; blanks >= 2 {
				return finish(true)
			}
			kept = append(kept, l)
			continue
		}
		blanks = 0
		if n := len(kept); n >= 2 && kept[n-1] == l && kept[n-2] == l {
			return finish(true)
		}
		ind := indentOf(l)
		if !bodyOfPrevious && ind == current && continues.MatchString(l) && !returned {
			kept = append(kept, l)
			continue
		}
		if ind < bodyIndent || returned {
			// The line that closes the opened block belongs to it.
			if opens && ind >= current && ind < bodyIndent && closingLine.MatchString(l) {
				kept = append(kept, l)
			}
			return finish(true)
		}
		kept = append(kept, l)
		if ind == bodyIndent {
			statements++
			if endsBlock.MatchString(l) {
				returned = true
			}
		}
	}
	return finish(false)
}

var trailingBlank = regexp.MustCompile(`(?:\n[ \t]*)+$`)

func trimTrailingBlank(s string) string { return trailingBlank.ReplaceAllString(s, "") }

// dropEchoes: a completion that ends with the lines the document continues
// with would insert them twice.
func dropEchoes(text, suffix string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	var next []string
	for _, l := range strings.Split(suffix, "\n") {
		if t := strings.TrimSpace(l); t != "" {
			next = append(next, t)
		}
	}
	lines := strings.Split(text, "\n")
	for len(lines) > 1 && len(next) > 0 {
		last := strings.TrimSpace(lines[len(lines)-1])
		if last == "" || last != next[0] {
			break
		}
		lines = lines[:len(lines)-1]
	}
	result := trimTrailingBlank(strings.Join(lines, "\n"))
	rest := strings.TrimSpace(strings.SplitN(suffix, "\n", 2)[0])
	if rest != "" && strings.TrimSpace(result) == rest {
		return ""
	}
	if len(next) > 0 && !strings.Contains(result, "\n") && strings.TrimSpace(result) == next[0] && rest == "" && len(strings.TrimSpace(result)) > 2 {
		return ""
	}
	return result
}
