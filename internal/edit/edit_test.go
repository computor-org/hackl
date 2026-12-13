package edit

import (
	"reflect"
	"regexp"
	"testing"
)

const py = "def f(a):\n    if a:\n        return 1\n    return 2\n"

func apply1(t *testing.T, text, old, new string) (string, []Kind, error) {
	t.Helper()
	return Apply(text, []Hunk{{Old: old, New: new}})
}

func expect(t *testing.T, text, old, new, want string, kind Kind) {
	t.Helper()
	got, kinds, err := apply1(t, text, old, new)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if kind != "" && !reflect.DeepEqual(kinds, []Kind{kind}) {
		t.Errorf("kinds %v want %v", kinds, kind)
	}
}

func TestTrailingSpacesMatchWholeLines(t *testing.T) {
	expect(t, py, "    if a:  \n        return 1   \n", "    if a:\n        return 3\n", "def f(a):\n    if a:\n        return 3\n    return 2\n", TrailingSpace)
}

func TestHunkWithoutIndentationIsReindented(t *testing.T) {
	expect(t, py, "if a:\n    return 1\n", "if a:\n    log(a)\n    return 1\n", "def f(a):\n    if a:\n        log(a)\n        return 1\n    return 2\n", Indent)
}

func TestHunkIndentedDeeperLosesExtraIndentation(t *testing.T) {
	expect(t, py, "        if a:\n            return 1", "        if not a:\n            return 1", "def f(a):\n    if not a:\n        return 1\n    return 2\n", "")
}

func TestDifferentShiftsAreNotOneShift(t *testing.T) {
	if _, _, err := apply1(t, py, "if a:\nreturn 1\n", "x"); err == nil {
		t.Error("applied")
	}
}

func TestCurlyQuotesMatchASCII(t *testing.T) {
	expect(t, "msg = \"it's - ok\"\n", "msg = \u201cit\u2019s \u2013 ok\u201d", `msg = "fine"`, "msg = \"fine\"\n", Punctuation)
}

func TestCopiedLineNumbersAreRemoved(t *testing.T) {
	expect(t, py, "2:     if a:\n3:         return 1", "2:     if a:\n3:         return 0", "def f(a):\n    if a:\n        return 0\n    return 2\n", LineNumbers)
}

func TestCRLFFilesKeepLineEndings(t *testing.T) {
	expect(t, "a\r\n  b\r\n  c\r\n", "b\nc", "b\nB\nc", "a\r\n  b\r\n  B\r\n  c\r\n", "")
}

func TestAmbiguousMatchIsRefused(t *testing.T) {
	_, _, err := apply1(t, "  x = 1\n    x = 1\n", "x = 1", "x = 2")
	if err == nil || !regexp.MustCompile("several places").MatchString(err.Error()) {
		t.Error(err)
	}
}

func TestMissNamesClosestLines(t *testing.T) {
	_, _, err := apply1(t, py, "    if a:\n        return 7\n    return 2", "x")
	if err == nil || !regexp.MustCompile(`closest lines in the file are:\n1: def f\(a\):\n2:     if a:`).MatchString(err.Error()) {
		t.Error(err)
	}
}

func TestMissSaysNewTextIsAlreadyThere(t *testing.T) {
	_, _, err := apply1(t, py, "return 9", "return 2")
	if err == nil || !regexp.MustCompile("already in the file").MatchString(err.Error()) {
		t.Error(err)
	}
}

func TestFailedHunkLeavesTextUntouched(t *testing.T) {
	got, _, err := Apply(py, []Hunk{{Old: "return 1", New: "return 5"}, {Old: "nope", New: "x"}})
	if err == nil || got != py {
		t.Errorf("%q %v", got, err)
	}
}

func TestSummaryNamesFuzzyHunks(t *testing.T) {
	if s := Summary("a.py", []Kind{Exact}); s != "Replaced text in a.py." {
		t.Error(s)
	}
	if s := Summary("a.py", []Kind{Exact, Indent}); s != "Applied 2 edits in a.py. Edit 2 matched ignoring indentation; new_text was re-indented to match." {
		t.Error(s)
	}
}

func TestOverwriteRefusesLargeFilesAndElision(t *testing.T) {
	if OverwriteRefusal("a", "x\n", "y\n", false) != "" {
		t.Error("small file refused")
	}
	if OverwriteRefusal("a", "x\n", "y\n// ... existing code\n", true) == "" {
		t.Error("elision accepted")
	}
	big := make([]byte, MaxOverwriteLines+1)
	for i := range big {
		big[i] = '\n'
	}
	if OverwriteRefusal("a", string(big), "y", false) == "" {
		t.Error("large file accepted")
	}
	if OverwriteRefusal("a", string(big), "y", true) != "" {
		t.Error("own large file refused")
	}
}

func TestHunksMatchTheOriginalText(t *testing.T) {
	// Against the original "b" is unique, one after another it would match twice.
	got, _, err := Apply("a\nb\n", []Hunk{{Old: "a", New: "b"}, {Old: "b", New: "c"}})
	if err != nil || got != "b\nc\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	// A hunk written against the text an earlier one leaves still applies.
	got, _, err = Apply("x = 1\n", []Hunk{{Old: "x = 1", New: "x = 2"}, {Old: "x = 2", New: "x = 3"}})
	if err != nil || got != "x = 3\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, _, err := Apply("abc\n", []Hunk{{Old: "ab", New: "X"}, {Old: "bc", New: "Y"}}); err == nil || !regexp.MustCompile("overlapping").MatchString(err.Error()) {
		t.Fatalf("overlap: %v", err)
	}
}
