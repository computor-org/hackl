package prompt

import (
	"strings"
	"testing"
)

func TestEditorContextListsFilesCursorsAndSelections(t *testing.T) {
	if got := EditorContext(nil, 1000); got != "" {
		t.Errorf("no documents: %q", got)
	}
	got := EditorContext([]EditorDocument{
		{Path: "example.ts", LanguageID: "typescript", Active: true, CursorLine: 2, CursorCharacter: 8, Selection: &Selection{2, 3, 2, 8}},
		{Path: "a.txt"},
		{Path: "b.ts", LanguageID: "typescript", CursorLine: 5, CursorCharacter: 1, Selection: &Selection{2, 1, 4, 3}, SelectionText: "line2\nline3"},
	}, 1000)
	want := "ctx (read_file max 1000 chars):\n" +
		"- example.ts [active typescript] cur 2:8 sel 2:3-8\n" +
		"- a.txt [open ]\n" +
		"- b.ts [open typescript] cur 5:1 sel 2:1-4:3\nselection:\n```typescript\nline2\nline3\n```"
	if got != want {
		t.Errorf("%q", got)
	}
}

func TestLongSelectionsAreCutAndSaySo(t *testing.T) {
	got := EditorContext([]EditorDocument{{Path: "c.txt", SelectionText: strings.Repeat("a", maxSelectionChars+5)}}, 1000)
	if !strings.HasSuffix(got, strings.Repeat("a", 3)+"\n...(selection truncated)\n```") || strings.Contains(got, strings.Repeat("a", maxSelectionChars+1)) {
		t.Errorf("%q", got[len(got)-60:])
	}
}

func TestTurnPromptExpandsReviewAndFillsEmptyPrompts(t *testing.T) {
	note := []Target{{ID: "ann", Kind: "source-range", Metadata: map[string]any{"note": "please clarify"}}}
	for _, c := range []struct {
		typed    string
		annotate bool
		targets  []Target
		want     string
	}{
		{" /review ", false, nil, Review("")},
		{"/review file", false, nil, "/review file"},
		{" fix it ", true, note, "fix it"},
		{"  ", true, nil, annotateRequest},
		{"", false, note, notesRequest},
		{"", false, nil, ""},
	} {
		if got := TurnPrompt(c.typed, c.annotate, c.targets); got != c.want {
			t.Errorf("%q: %q", c.typed, got)
		}
	}
	if Review("only the parser") != reviewRequest+" only the parser" {
		t.Error(Review("only the parser"))
	}
}
