package term

import "strings"

// renderTable draws a pipe table with box borders, each column as wide as
// its content needs. When the terminal is too narrow for the shortest
// layout, every row becomes a block of "header: value" lines instead.
func (m *Markdown) renderTable(rows []string) []string {
	header := splitRow(rows[0])
	aligns := alignments(splitRow(rows[1]))
	n := len(header)
	cells := [][]string{}
	for _, r := range append([]string{rows[0]}, rows[2:]...) {
		raw := splitRow(r)
		row := make([]string, n)
		for c := range row {
			if c < len(raw) {
				row[c] = m.inline(raw[c])
			}
		}
		cells = append(cells, row)
	}
	widths := columnWidths(cells, m.width()-3*n-1)
	if widths == nil {
		return m.records(cells)
	}
	border := func(l, mid, r string) string {
		parts := make([]string, n)
		for c, w := range widths {
			parts[c] = strings.Repeat("─", w+2)
		}
		return m.paint(dimStyle, l+strings.Join(parts, mid)+r)
	}
	out := []string{border("┌", "┬", "┐")}
	bar := m.paint(dimStyle, "│")
	for i, row := range cells {
		wrapped := make([][]string, n)
		height := 1
		for c, cell := range row {
			if i == 0 {
				cell = m.paint(boldStyle, cell)
			}
			wrapped[c] = Wrap(cell, widths[c])
			height = max(height, len(wrapped[c]))
		}
		for h := 0; h < height; h++ {
			var b strings.Builder
			b.WriteString(bar)
			for c := range row {
				part := ""
				if h < len(wrapped[c]) {
					part = wrapped[c][h]
				}
				align := aligns[min(c, len(aligns)-1)]
				if i == 0 {
					align = 'l'
				}
				b.WriteString(" " + Pad(part, widths[c], align) + " " + bar)
			}
			out = append(out, b.String())
		}
		if i == 0 {
			out = append(out, border("├", "┼", "┤"))
		}
	}
	return append(out, border("└", "┴", "┘"))
}

// columnWidths gives each column its full width when everything fits,
// otherwise its longest word plus a share of the rest in proportion to how
// much more it wants. It returns nil when even the longest words do not fit.
func columnWidths(rows [][]string, avail int) []int {
	n := len(rows[0])
	natural, least := make([]int, n), make([]int, n)
	for _, row := range rows {
		for c, cell := range row {
			natural[c] = max(natural[c], Width(cell), 1)
			for _, w := range strings.Fields(stripEscapes(cell)) {
				least[c] = max(least[c], min(Width(w), 24))
			}
			least[c] = max(least[c], min(natural[c], 3))
		}
	}
	if sum(natural) <= avail {
		return natural
	}
	if sum(least) > avail {
		return nil
	}
	spare, want := avail-sum(least), sum(natural)-sum(least)
	widths := make([]int, n)
	given := 0
	for c := range widths {
		extra := (natural[c] - least[c]) * spare / max(want, 1)
		widths[c] = least[c] + extra
		given += extra
	}
	for c := 0; given < spare && c < n; c++ {
		if widths[c] < natural[c] {
			widths[c]++
			given++
		}
	}
	return widths
}

func (m *Markdown) records(rows [][]string) []string {
	var out []string
	for i, row := range rows[1:] {
		if i > 0 {
			out = append(out, m.paint(dimStyle, strings.Repeat("─", min(m.width(), 40))))
		}
		for c, cell := range row {
			label := stripEscapes(rows[0][c]) + ": "
			lines := Wrap(cell, m.width()-Width(label))
			for j, l := range lines {
				if j == 0 {
					out = append(out, m.paint(boldStyle, label)+l)
				} else {
					out = append(out, strings.Repeat(" ", Width(label))+l)
				}
			}
		}
	}
	return out
}

// splitRow splits a table row at pipes outside code spans and escapes.
func splitRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}
	var cells []string
	var cur strings.Builder
	inCode := false
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == '|':
			cur.WriteByte('|')
			i++
		case s[i] == '`':
			inCode = !inCode
			cur.WriteByte('`')
		case s[i] == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(s[i])
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func alignments(cells []string) []byte {
	out := make([]byte, len(cells))
	for i, c := range cells {
		switch left, right := strings.HasPrefix(c, ":"), strings.HasSuffix(c, ":"); {
		case left && right:
			out[i] = 'c'
		case right:
			out[i] = 'r'
		default:
			out[i] = 'l'
		}
	}
	if len(out) == 0 {
		return []byte{'l'}
	}
	return out
}

func stripEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i = skipEscape(s, i)
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}
