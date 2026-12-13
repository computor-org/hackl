// Package edit locates and applies replace_text hunks. Exact text wins. Local
// models often get the indentation, trailing spaces or typographic quotes of a
// hunk slightly wrong, so whole-line matching then ignores exactly those
// differences, one tier at a time, and still requires a unique match. Looser
// similarity matching is left out on purpose: it applies edits in the wrong
// place without saying so.
package edit

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Hunk is one replacement.
type Hunk struct {
	Old string `json:"old_text"`
	New string `json:"new_text"`
}

// Kind says which tier matched a hunk.
type Kind string

const (
	Exact         Kind = "exact"
	TrailingSpace Kind = "trailing-space"
	Indent        Kind = "indent"
	Punctuation   Kind = "punctuation"
	LineNumbers   Kind = "line-numbers"
)

type located struct {
	start, end  int
	replacement string
	kind        Kind
}

type miss int

const (
	found miss = iota
	none
	several
)

// Apply locates every hunk in the original text, as models write them against
// the file they read, and applies all or nothing. Hunks that only match one
// after another, each in the text the earlier ones left, are applied that way.
func Apply(text string, hunks []Hunk) (string, []Kind, error) {
	locs := make([]located, len(hunks))
	for i, h := range hunks {
		loc, m := Locate(text, h)
		if m != found {
			if out, kinds, err := applyInOrder(text, hunks); err == nil {
				return out, kinds, nil
			}
			return text, nil, fmt.Errorf("%s", missMessage(text, hunks, i, m))
		}
		locs[i] = loc
	}
	order := make([]int, len(locs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return locs[order[a]].start < locs[order[b]].start })
	for k := 1; k < len(order); k++ {
		a, b := order[k-1], order[k]
		if locs[b].start < locs[a].end {
			return text, nil, fmt.Errorf("Edits %d and %d change overlapping text. Merge them into one edit. Nothing was changed.", min(a, b)+1, max(a, b)+1)
		}
	}
	out := text
	for k := len(order) - 1; k >= 0; k-- {
		l := locs[order[k]]
		out = out[:l.start] + l.replacement + out[l.end:]
	}
	kinds := make([]Kind, len(locs))
	for i, l := range locs {
		kinds[i] = l.kind
	}
	return out, kinds, nil
}

func applyInOrder(text string, hunks []Hunk) (string, []Kind, error) {
	current := text
	var kinds []Kind
	for _, h := range hunks {
		loc, m := Locate(current, h)
		if m != found {
			return text, nil, fmt.Errorf("no match")
		}
		current = current[:loc.start] + loc.replacement + current[loc.end:]
		kinds = append(kinds, loc.kind)
	}
	return current, kinds, nil
}

var kindNote = map[Kind]string{
	TrailingSpace: "ignoring trailing spaces",
	Indent:        "ignoring indentation; new_text was re-indented to match",
	Punctuation:   "ignoring quote and dash styles",
	LineNumbers:   "after removing read_file line numbers",
}

// Summary is the tool result, so the model learns which hunks needed help.
func Summary(path string, kinds []Kind) string {
	parts := []string{fmt.Sprintf("Replaced text in %s.", path)}
	if len(kinds) > 1 {
		parts[0] = fmt.Sprintf("Applied %d edits in %s.", len(kinds), path)
	}
	for i, k := range kinds {
		if k == Exact {
			continue
		}
		prefix := ""
		if len(kinds) > 1 {
			prefix = fmt.Sprintf("Edit %d ", i+1)
		}
		parts = append(parts, fmt.Sprintf("%smatched %s.", prefix, kindNote[k]))
	}
	return strings.Join(parts, " ")
}

// Locate finds the unique place a hunk applies to.
func Locate(text string, h Hunk) (located, miss) {
	if loc, m := locateExact(text, h); m != none {
		return loc, m
	}
	for _, tier := range lineTiers {
		if loc, m := locateLines(text, h, tier); m != none {
			return loc, m
		}
	}
	if stripped, ok := stripLineNumbers(h.Old); ok {
		newText, ok := stripLineNumbers(h.New)
		if !ok {
			newText = h.New
		}
		loc, m := Locate(text, Hunk{Old: stripped, New: newText})
		if m == found {
			loc.kind = LineNumbers
		}
		return loc, m
	}
	return located{}, none
}

func locateExact(text string, h Hunk) (located, miss) {
	first := strings.Index(text, h.Old)
	if first < 0 {
		return located{}, none
	}
	if strings.Contains(text[first+1:], h.Old) {
		return located{}, several
	}
	return located{start: first, end: first + len(h.Old), replacement: h.New, kind: Exact}, found
}

type line struct {
	text       string
	start, end int
}

func splitLines(text string) []line {
	var lines []line
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '\n' {
			continue
		}
		end := i
		if end > start && text[end-1] == '\r' {
			end--
		}
		lines = append(lines, line{text[start:end], start, end})
		start = i + 1
	}
	return append(lines, line{text[start:], start, len(text)})
}

var finalBreak = regexp.MustCompile(`\r?\n$`)
var lineBreak = regexp.MustCompile(`\r?\n`)

// hunkLines drops the final line break, which whole-line matching keeps.
func hunkLines(text string) []string {
	return lineBreak.Split(finalBreak.ReplaceAllString(text, ""), -1)
}

type tier struct {
	kind Kind
	same func(a, b string) bool
}

var lineTiers = []tier{
	{TrailingSpace, func(a, b string) bool { return trimEnd(a) == trimEnd(b) }},
	{Indent, func(a, b string) bool { return strings.TrimSpace(a) == strings.TrimSpace(b) }},
	{Punctuation, func(a, b string) bool {
		return asciiPunctuation(strings.TrimSpace(a)) == asciiPunctuation(strings.TrimSpace(b))
	}},
}

func trimEnd(s string) string { return strings.TrimRightFunc(s, unicode.IsSpace) }

func blank(s string) bool { return strings.TrimSpace(s) == "" }

func locateLines(text string, h Hunk, t tier) (located, miss) {
	fileLines := splitLines(text)
	oldLines := hunkLines(h.Old)
	allBlank := true
	for _, l := range oldLines {
		if !blank(l) {
			allBlank = false
		}
	}
	if allBlank {
		return located{}, none
	}
	foundAt := -1
	for i := 0; i+len(oldLines) <= len(fileLines); i++ {
		match := true
		for k, l := range oldLines {
			if !t.same(fileLines[i+k].text, l) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if t.kind != TrailingSpace {
			if _, ok := indentShift(texts(fileLines[i:i+len(oldLines)]), oldLines); !ok {
				continue
			}
		}
		if foundAt >= 0 {
			return located{}, several
		}
		foundAt = i
	}
	if foundAt < 0 {
		return located{}, none
	}
	matched := fileLines[foundAt : foundAt+len(oldLines)]
	eol := "\n"
	if strings.HasPrefix(text[matched[0].end:], "\r\n") {
		eol = "\r\n"
	}
	sh, _ := indentShift(texts(matched), oldLines)
	var newLines []string
	if h.New != "" {
		for _, l := range hunkLines(h.New) {
			newLines = append(newLines, reindent(l, sh))
		}
	}
	return located{start: matched[0].start, end: matched[len(matched)-1].end, replacement: strings.Join(newLines, eol), kind: t.kind}, found
}

func texts(lines []line) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

type shift struct{ add, remove string }

// indentShift: the file indents the hunk by a constant prefix more (add) or
// less (remove). Anything else, such as tabs against spaces on some lines, is
// not one shift.
func indentShift(fileLines, oldLines []string) (shift, bool) {
	var s *shift
	for k, l := range oldLines {
		if blank(l) {
			continue
		}
		fi, oi := leading(fileLines[k]), leading(l)
		var next shift
		switch {
		case strings.HasSuffix(fi, oi):
			next = shift{add: fi[:len(fi)-len(oi)]}
		case strings.HasSuffix(oi, fi):
			next = shift{remove: oi[:len(oi)-len(fi)]}
		default:
			return shift{}, false
		}
		if s != nil && *s != next {
			return shift{}, false
		}
		s = &next
	}
	if s == nil {
		return shift{}, true
	}
	return *s, true
}

func reindent(l string, s shift) string {
	if blank(l) {
		return l
	}
	if s.remove != "" && strings.HasPrefix(l, s.remove) {
		return l[len(s.remove):]
	}
	return s.add + l
}

func leading(l string) string { return l[:len(l)-len(strings.TrimLeft(l, " \t"))] }

var punct = strings.NewReplacer(
	"\u2018", "'", "\u2019", "'", "\u201a", "'", "\u201b", "'",
	"\u201c", `"`, "\u201d", `"`, "\u201e", `"`, "\u201f", `"`,
	"\u2010", "-", "\u2011", "-", "\u2012", "-", "\u2013", "-", "\u2014", "-", "\u2015", "-", "\u2212", "-",
	"\u2026", "...",
)
var oddSpace = regexp.MustCompile(`[\x{00a0}\x{2000}-\x{200b}\x{202f}\x{205f}\x{3000}]`)

func asciiPunctuation(s string) string { return oddSpace.ReplaceAllString(punct.Replace(s), " ") }

var numberPrefix = regexp.MustCompile(`^\s*\d+: `)

// stripLineNumbers undoes the "12: " prefixes models copy from read_file output.
func stripLineNumbers(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	numbered := 0
	for _, l := range lines {
		if blank(l) {
			continue
		}
		if !numberPrefix.MatchString(l) {
			return "", false
		}
		numbered++
	}
	if numbered == 0 {
		return "", false
	}
	for i, l := range lines {
		lines[i] = numberPrefix.ReplaceAllString(l, "")
	}
	return strings.Join(lines, "\n"), true
}

const hintLines = 12

// missMessage gives the model what it needs to fix the hunk in one retry
// instead of re-reading the file.
func missMessage(text string, hunks []Hunk, index int, m miss) string {
	which, unchanged := "", " Nothing was changed."
	if len(hunks) > 1 {
		which = fmt.Sprintf("Edit %d of %d: ", index+1, len(hunks))
		unchanged = " Nothing was changed. Resend all edits with this one corrected."
	}
	h := hunks[index]
	if m == several {
		return which + "old_text matches several places. Add surrounding lines so it matches once." + unchanged
	}
	if !blank(h.New) && strings.Contains(text, h.New) {
		return which + "old_text was not found, but new_text is already in the file, so this edit may already be applied." + unchanged
	}
	hint := " Read the file again before retrying."
	if nearest := nearestLines(text, h.Old); nearest != "" {
		hint = "\nThe closest lines in the file are:\n" + nearest
	}
	return which + "old_text was not found." + unchanged + hint
}

// nearestLines is the window where most hunk lines appear, ignoring
// whitespace, if at least half of them do.
func nearestLines(text, old string) string {
	fileLines := texts(splitLines(text))
	var oldLines []string
	for _, l := range hunkLines(old) {
		if t := strings.TrimSpace(l); t != "" {
			oldLines = append(oldLines, t)
		}
	}
	if len(oldLines) == 0 {
		return ""
	}
	wanted := map[string]bool{}
	for _, l := range oldLines {
		wanted[l] = true
	}
	bestStart, bestVotes := -1, 0
	for i := range fileLines {
		votes := 0
		for k := 0; k < len(oldLines) && i+k < len(fileLines); k++ {
			if wanted[strings.TrimSpace(fileLines[i+k])] {
				votes++
			}
		}
		if votes > bestVotes {
			bestStart, bestVotes = i, votes
		}
	}
	if bestVotes*2 < len(oldLines) {
		return ""
	}
	from := max(0, bestStart-1)
	to := min(len(fileLines), from+min(hintLines, len(oldLines)+2))
	var out []string
	for k, l := range fileLines[from:to] {
		out = append(out, fmt.Sprintf("%d: %s", from+k+1, l))
	}
	return strings.Join(out, "\n")
}

// MaxOverwriteLines bounds whole-file rewrites. They suit small files, where
// models make fewer mistakes than with hunks. Larger files and rewrites that
// elide code ("... rest unchanged") would silently lose text.
const MaxOverwriteLines = 400

var elision = regexp.MustCompile(`(?im)^\s*(?://|#|/\*|<!--|--)?\s*\.\.\.?\s*(?:\(?\s*)?(?:existing|rest|remaining|unchanged|same|other|previous)\b`)

// OverwriteRefusal explains why create_file may not replace existing, or "".
// own is true for a file create_file wrote in this session, whose whole text
// the model knows, so its length does not matter.
func OverwriteRefusal(path, existing, content string, own bool) string {
	lines := strings.Count(existing, "\n") + 1
	if !own && lines > MaxOverwriteLines {
		return fmt.Sprintf("%s has %d lines; overwrite is for files up to %d lines. Use replace_text.", path, lines, MaxOverwriteLines)
	}
	if elision.MatchString(content) {
		return `content elides code ("... existing code"). Write the whole file, or use replace_text.`
	}
	return ""
}
