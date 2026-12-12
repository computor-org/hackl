package fim

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func TestModes(t *testing.T) {
	cases := []struct {
		prefix, suffix, setting string
		want                    Mode
	}{
		{"def area(r):", "", "auto", Multi}, {"    ", "", "auto", Multi}, {"function f() {", "}", "auto", Multi},
		{"    total = ", "", "auto", Single}, {"    # compute the area:", "", "auto", Single}, {"def area(r):", "", "off", Single},
		{"    total = ", "", "always", Multi}, {"print(", "value)", "auto", Skip}, {"print(", ")", "auto", Single}, {"x = f(a", ");", "auto", Single},
	}
	for _, c := range cases {
		if got := ChooseMode(c.prefix, c.suffix, c.setting); got != c.want {
			t.Errorf("%q %q %s: %d", c.prefix, c.suffix, c.setting, got)
		}
	}
}

func shape(t *testing.T, raw string, s Shape, ended bool, want string) {
	t.Helper()
	if got := ShapeCompletion(raw, s, ended); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestBlocksEndByStructure(t *testing.T) {
	shape(t, " {\n  if (x) {\n    return 1;\n  }\n  return 0;\n}\n\nfunction other() {\n", Shape{LinePrefix: "function f(x)", Suffix: "\n", Mode: Multi}, true,
		" {\n  if (x) {\n    return 1;\n  }\n  return 0;\n}")
	shape(t, "\n    return 3.14159 * r * r\n\ndef volume(r):\n    return 4", Shape{LinePrefix: "def area(r):", Mode: Multi}, true, "\n    return 3.14159 * r * r")
	shape(t, "\n    x += 1\n    x += 1\n    x += 1\n    x += 1", Shape{LinePrefix: "while x < 9:", Mode: Multi}, true, "\n    x += 1\n    x += 1")
}

func TestSingleLines(t *testing.T) {
	if StopsAtNewline(Single, "def area(r):") || !StopsAtNewline(Single, "    total = ") {
		t.Error("stops")
	}
	shape(t, "\n    return r * r\n", Shape{LinePrefix: "def area(r):", Mode: Single}, true, "\n    return r * r")
	shape(t, "sum(xs)\nprint(total)", Shape{LinePrefix: "total = ", Mode: Single}, true, "sum(xs)")
}

func TestEchoesAreDropped(t *testing.T) {
	shape(t, "\n    a = 1\n    return a\n", Shape{LinePrefix: "def f():", Suffix: "\n    return a\n", Mode: Multi}, true, "\n    a = 1")
	shape(t, "return a", Shape{LinePrefix: "    ", Suffix: "\n    return a\n", Mode: Single}, true, "")
}

func TestWindowAnchorsAndLimits(t *testing.T) {
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i)
	}
	a, b := MakeWindow(lines, 200, 3), MakeWindow(lines, 220, 3)
	if strings.SplitN(a.Prefix, "\n", 2)[0] != strings.SplitN(b.Prefix, "\n", 2)[0] || strings.Count(a.Prefix, "\n") < 63 {
		t.Error("head moved")
	}
	if !regexp.MustCompile(`^e 200\nline 201`).MatchString(a.Suffix) {
		t.Error(a.Suffix[:20])
	}
	long := make([]string, 300)
	for i := range long {
		long[i] = strings.Repeat("x", 150)
	}
	w := MakeWindow(long, 250, 0)
	if len(w.Prefix) > 6000 || !strings.HasPrefix(w.Prefix, "x") {
		t.Error(len(w.Prefix))
	}
}

func TestCacheAnswersTypingAlong(t *testing.T) {
	var c Cache
	ctx := CacheContext("def f():\n    ret", "\nprint(f())")
	c.Remember(ctx, "    ret", "urn 42")
	for typed, want := range map[string]string{"    ret": "urn 42", "    retur": "n 42", "    return 4": "2", "    return 42": "", "    rex": ""} {
		if got, _ := c.Lookup(ctx, typed); got != want {
			t.Errorf("%q: %q", typed, got)
		}
	}
	if _, ok := c.Lookup(CacheContext("def g():\n    ret", "\nprint(f())"), "    ret"); ok {
		t.Error("other context")
	}
}

func TestSnippets(t *testing.T) {
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, fmt.Sprintf("noise_%d = %d", i, i))
	}
	lines = append(lines, "def compute_area(radius):", "    return PI_CONSTANT * radius * radius")
	s, ok := BestSnippet("geometry.py", strings.Join(lines, "\n"), "area = compute_area(radius) * PI_CONSTANT")
	if !ok || !strings.Contains(s.Text, "def compute_area") {
		t.Error(s)
	}
	if _, ok := BestSnippet("x.py", "nothing shared here", "area = compute_area(radius)"); ok {
		t.Error("unrelated snippet")
	}
}

func TestIndentedEmptyLineAndRambling(t *testing.T) {
	shape(t, "        counts[w] += 1\n    return counts", Shape{LinePrefix: "        ", PreviousLine: "    for w in words:", Mode: Multi}, true, "counts[w] += 1")
	ctx := Shape{LinePrefix: "        ", PreviousLine: "    for w in words:", Suffix: "\n    return counts\n", Mode: Multi}
	rambling := "counts[w] = counts.get(w, 0) + 1\n        print(counts)\n        print(w)\n        print(words)\n"
	if !IsFinal(rambling, ctx, 2) {
		t.Error("rambling not final")
	}
	shape(t, rambling, ctx, false, "counts[w] = counts.get(w, 0) + 1")
	ifElse := "if w in counts:\n            counts[w] += 1\n        else:\n            counts[w] = 1\n    return counts\n\ndef again():"
	if IsFinal(ifElse[:40], ctx, 2) {
		t.Error("partial if final")
	}
	shape(t, ifElse, ctx, false, "if w in counts:\n            counts[w] += 1\n        else:\n            counts[w] = 1")
	ret := Shape{LinePrefix: "    ", PreviousLine: "def area(r):", Suffix: "\n\ndef main():\n", Mode: Multi}
	shape(t, "return 3.14 * r * r\n    print('junk')\n", ret, false, "return 3.14 * r * r")
	if !IsFinal("return 3.14 * r * r\n    print('junk')\n", ret, 16) {
		t.Error("return not final")
	}
}

// Qwen4 formats an argument over several lines and indents it; in the middle
// of a line the suggestion is that argument on one line.
func TestMidLineSuggestionsStayOnTheLine(t *testing.T) {
	if StopsAtNewline(Single, "total = sum(") || !StopsAtNewline(Single, "total = ") {
		t.Error("stops inside brackets")
	}
	shape(t, "    (\n        value\n        for value in values\n        if value % 2 == 0\n    )", Shape{LinePrefix: "total = sum(", Suffix: ")\n", Mode: Single}, true,
		"(value for value in values if value % 2 == 0)")
	shape(t, "  (num) => num % 2 === 0\n);\nconsole.log(evens);", Shape{LinePrefix: "const evens = nums.filter(", Suffix: ");\n", Mode: Single}, true,
		"(num) => num % 2 === 0")
	shape(t, "    (", Shape{LinePrefix: "total = sum(", Suffix: ")\n", Mode: Single}, false, "")
	shape(t, " math.pi * r ** 2\nprint(area)", Shape{LinePrefix: "area =", Mode: Single}, true, " math.pi * r ** 2")
	shape(t, "area = math.pi * r * r\nprint(area)", Shape{LinePrefix: "area = ", Mode: Single}, true, "math.pi * r * r")
	if m := ChooseMode("total = sum(", ")", "auto"); m != Single {
		t.Errorf("inside brackets: %v", m)
	}
	if !IsFinal("    (\n        value\n    )\n", Shape{LinePrefix: "sum(", Mode: Single}, 2) || IsFinal("    (\n        value\n", Shape{LinePrefix: "sum(", Mode: Single}, 2) {
		t.Error("a folded suggestion is final once its brackets close")
	}
}
