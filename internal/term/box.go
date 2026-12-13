package term

import "strings"

// box is a block of text lines with a baseline row, the row that lines up
// with the text around it. Display math is built from boxes.
type box struct {
	lines []string
	base  int
	op    bool // a big operator such as ∑, which takes its limits above and below
}

func text(s string) box { return box{lines: []string{s}} }

func (b box) width() int {
	w := 0
	for _, l := range b.lines {
		w = max(w, Width(l))
	}
	return w
}

func (b box) flat() string {
	if len(b.lines) == 1 {
		return b.lines[0]
	}
	parts := make([]string, 0, len(b.lines))
	for _, l := range b.lines {
		if t := strings.TrimSpace(l); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

// hjoin sets boxes side by side with their baselines on one row.
func hjoin(bs ...box) box {
	var kept []box
	for _, b := range bs {
		if len(b.lines) > 0 && b.width() > 0 {
			kept = append(kept, b)
		}
	}
	if len(kept) == 0 {
		return text("")
	}
	if len(kept) == 1 {
		return kept[0]
	}
	above, below := 0, 0
	for _, b := range kept {
		above = max(above, b.base)
		below = max(below, len(b.lines)-1-b.base)
	}
	rows := make([]strings.Builder, above+below+1)
	for _, b := range kept {
		w, top := b.width(), above-b.base
		for r := range rows {
			line := ""
			if i := r - top; i >= 0 && i < len(b.lines) {
				line = b.lines[i]
			}
			rows[r].WriteString(Pad(line, w, 'l'))
		}
	}
	out := box{base: above}
	for i := range rows {
		out.lines = append(out.lines, strings.TrimRight(rows[i].String(), " "))
	}
	return out
}

// vstack centers boxes above each other; base is the baseline row of the
// result.
func vstack(base int, bs ...box) box {
	w := 0
	for _, b := range bs {
		w = max(w, b.width())
	}
	var out box
	for _, b := range bs {
		for _, l := range b.lines {
			out.lines = append(out.lines, strings.TrimRight(Pad(l, w, 'c'), " "))
		}
	}
	out.base = base
	return out
}

func fraction(num, den box) box {
	w := max(num.width(), den.width()) + 2
	bar := text(strings.Repeat("─", w))
	return vstack(len(num.lines), num, bar, den)
}

// withLimits puts sup above and sub below an operator.
func withLimits(op, sup, sub box) box {
	var parts []box
	base := op.base
	if len(sup.lines) > 0 && sup.width() > 0 {
		parts = append(parts, sup)
		base += len(sup.lines)
	}
	parts = append(parts, op)
	if len(sub.lines) > 0 && sub.width() > 0 {
		parts = append(parts, sub)
	}
	return vstack(base, parts...)
}

// scripts raises sup above and lowers sub below the baseline, right of b.
func scripts(b, sup, sub box) box {
	hasSup, hasSub := sup.width() > 0, sub.width() > 0
	var col box
	switch {
	case hasSup && hasSub:
		col = vstack(len(sup.lines), sup, text(""), sub)
	case hasSup:
		col = vstack(len(sup.lines), sup, text(""))
	default:
		col = vstack(0, text(""), sub)
	}
	col = box{lines: leftAlign(col.lines), base: col.base}
	return hjoin(b, col)
}

// leftAlign undoes vstack's centering, since scripts start at one column.
func leftAlign(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimLeft(l, " ")
	}
	return out
}

var tallDelims = map[string][3]string{
	"(": {"⎛", "⎜", "⎝"}, ")": {"⎞", "⎟", "⎠"},
	"[": {"⎡", "⎢", "⎣"}, "]": {"⎤", "⎥", "⎦"},
	"{": {"⎧", "⎨", "⎩"}, "}": {"⎫", "⎬", "⎭"},
	"|": {"│", "│", "│"}, "‖": {"║", "║", "║"},
	"⌈": {"⎡", "⎢", "⎢"}, "⌉": {"⎤", "⎥", "⎥"}, "⌊": {"⎢", "⎢", "⎣"}, "⌋": {"⎥", "⎥", "⎦"},
}

// delimiter is a bracket as tall as the box it encloses.
func delimiter(d string, height, base int) box {
	glyphs, ok := tallDelims[d]
	if d == "" || d == "." {
		return text("")
	}
	if height <= 1 || !ok {
		return box{lines: repeatLines(d, height), base: base}
	}
	lines := make([]string, height)
	for i := range lines {
		switch {
		case i == 0:
			lines[i] = glyphs[0]
		case i == height-1:
			lines[i] = glyphs[2]
		case d == "{" || d == "}":
			lines[i] = "⎪"
			if i == height/2 {
				lines[i] = glyphs[1]
			}
		default:
			lines[i] = glyphs[1]
		}
	}
	return box{lines: lines, base: base}
}

func repeatLines(s string, n int) []string {
	out := make([]string, max(n, 1))
	for i := range out {
		out[i] = s
	}
	return out
}

// radical draws a square root over a box of several lines.
func radical(b box) box {
	w := b.width()
	lines := []string{"  " + strings.Repeat("─", w+1)}
	for i, l := range b.lines {
		prefix := "  "
		if i == len(b.lines)-1 {
			prefix = "╲╱"
		}
		lines = append(lines, prefix+" "+l)
	}
	return box{lines: lines, base: b.base + 1}
}

// grid lays out matrix cells in columns, each cell centered.
func grid(rows [][]box, gap string, align byte) box {
	cols := 0
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	widths := make([]int, cols)
	for _, r := range rows {
		for c, cell := range r {
			widths[c] = max(widths[c], cell.width())
		}
	}
	var lines []string
	for _, r := range rows {
		var parts []box
		for c := 0; c < cols; c++ {
			cell := text("")
			if c < len(r) {
				cell = r[c]
			}
			padded := make([]string, len(cell.lines))
			for i, l := range cell.lines {
				padded[i] = Pad(l, widths[c], align)
			}
			if c > 0 {
				parts = append(parts, text(gap))
			}
			parts = append(parts, box{lines: padded, base: cell.base})
		}
		row := hjoin(parts...)
		lines = append(lines, row.lines...)
	}
	return box{lines: lines, base: len(lines) / 2}
}
