package term

import (
	"strings"
	"testing"
)

func render(t *testing.T, md string, width int, color bool) string {
	t.Helper()
	var b strings.Builder
	m := &Markdown{Out: &b, Width: width, Color: color}
	// Stream rune by rune, as a model does.
	for _, r := range md {
		m.Write(string(r))
	}
	m.Close()
	return b.String()
}

func TestInlineStylesAndPlainLayout(t *testing.T) {
	got := render(t, "Some **bold**, *em*, `code` and snake_case_name.\n", 80, true)
	for _, want := range []string{"\x1b[1mbold\x1b[22m", "\x1b[3mem\x1b[23m", "\x1b[36mcode\x1b[39m", "snake_case_name"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if plain := render(t, "- **a**\n", 80, false); plain != "• a\n" {
		t.Errorf("plain list: %q", plain)
	}
}

func TestMathKeepsPricesAndConvertsTeX(t *testing.T) {
	cases := map[string]string{
		"$5 and $10 stay\n":              "$5 and $10 stay\n",
		"so $E = mc^2$ holds\n":          "so E = mc² holds\n",
		`with \(\alpha_i/\beta\)` + "\n": "with αᵢ/β\n",
		"$\\frac{a+b}{c}$\n":             "(a+b)/c\n",
		"$\\unknown x$\n":                "\\unknown x\n",
	}
	for in, want := range cases {
		if got := render(t, in, 80, false); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestDisplayMathStacksFractionsAndLimits(t *testing.T) {
	got := DisplayMath(`\sum_{i=1}^{n} \frac{x}{y}`)
	want := []string{" n   x", " ∑  ───", "i=1  y"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	m := DisplayMath(`\begin{pmatrix} 1 & 2 \\ 3 & 4 \end{pmatrix}`)
	if len(m) != 2 || !strings.Contains(m[0], "⎛ 1  2 ⎞") || !strings.Contains(m[1], "⎝ 3  4 ⎠") {
		t.Errorf("matrix: %q", m)
	}
}

func TestTablesFitTheWidthOrBecomeRecords(t *testing.T) {
	md := "| Name | Value |\n|---|---:|\n| alpha | 1 |\n| beta | 22 |\nafter\n"
	got := render(t, md, 80, false)
	want := "┌───────┬───────┐\n│ Name  │ Value │\n├───────┼───────┤\n│ alpha │     1 │\n│ beta  │    22 │\n└───────┴───────┘\nafter\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	narrow := render(t, "| Long header one | Long header two |\n|---|---|\n| somewordsthatarelong | anotherlongword |\n", 40, false)
	if !strings.Contains(narrow, "Long header one: somewordsthatarelong") {
		t.Errorf("records: %q", narrow)
	}
	if got := render(t, "a | b is no table\nnext\n", 80, false); got != "a | b is no table\nnext\n" {
		t.Errorf("pipe in text: %q", got)
	}
}

func TestCodeBlocksAreHighlightedAndKeepTheirText(t *testing.T) {
	got := render(t, "```fortran\nprogram p ! note\nend program p\n```\n", 80, true)
	if !strings.Contains(got, "\x1b[35mprogram\x1b[39m") || !strings.Contains(got, "\x1b[90m! note\x1b[39m") {
		t.Errorf("highlight: %q", got)
	}
	plain := render(t, "```\n**not bold** $x$\n```\n", 80, true)
	if !strings.Contains(plain, "**not bold** $x$") {
		t.Errorf("code changed: %q", plain)
	}
}

func TestWrapKeepsStylesAcrossLines(t *testing.T) {
	lines := Wrap("\x1b[1mone two three\x1b[22m four", 8)
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "\x1b[1m") || !strings.HasSuffix(lines[0], reset) {
		t.Errorf("%q", lines)
	}
	if w := Width("界a\x1b[1mb\x1b[22m"); w != 4 {
		t.Errorf("width %d", w)
	}
}
