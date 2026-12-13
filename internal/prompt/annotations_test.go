package prompt

import (
	"strings"
	"testing"
)

func block(tag string, lines ...string) string {
	return "```" + tag + "\n" + strings.Join(lines, "\n") + "\n```"
}

func TestAnnotationsComeFromFencedJSONWithTheFirstSourceAsDefaultFile(t *testing.T) {
	answer := "Looks fine.\n" + block("hackl-annotations",
		`[{"uri":"file:///x.ts","startLine":10,"endLine":12,"severity":"WARNING","message":"bounds"},`,
		` {"startLine":4,"message":"fallback uri"}]`)
	targets := []Target{{ID: "x", Kind: "source-range", URI: "file:///x.ts", StartLine: 1, EndLine: 20},
		{ID: "f", Kind: "source-range", URI: "file:///fallback.ts", StartLine: 1, EndLine: 9}}
	// The default file is the first source target's.
	got := ParseAnnotations(answer, targets[1:])
	if got.Blocks != 1 || got.ParseErrors != 0 || len(got.Items) != 1 || got.Items[0].URI != "file:///fallback.ts" || got.Items[0].EndLine != 4 || got.Items[0].TargetID != "f" {
		t.Fatalf("%+v", got)
	}
	got = ParseAnnotations(answer, nil)
	if len(got.Items) != 1 || got.Items[0].Severity != "warning" || got.Dropped != 1 {
		t.Errorf("%+v", got)
	}
}

func TestAnnotationsAcceptLegacyTagsAndLocalModelWrappers(t *testing.T) {
	answer := strings.Join([]string{
		block("hackl-review", `{"uri":"file:///legacy.ts","start_line":3,"message":"legacy"}`),
		block("review", `{"uri":"file:///review.ts","line":"7","message":"review"}`),
		block("hackl-annotations", "json", `{"annotations":[{"uri":"file:///wrapped.ts","startLine":8,"severity":"suggestion","message":"wrapped"}]}`),
		block("hackl-annotations", "Here are the annotations:", `[{"uri":"file:///prose.ts","line":2,"message":"prose"}]`, "Done."),
	}, "\n")
	got := ParseAnnotations(answer, nil)
	var where []string
	for _, a := range got.Items {
		where = append(where, a.URI[len("file:///"):]+":"+a.Severity)
	}
	if got.ParseErrors != 0 || strings.Join(where, " ") != "legacy.ts:note review.ts:note wrapped.ts:suggestion prose.ts:note" || got.Items[1].EndLine != 7 {
		t.Errorf("%+v", got)
	}
}

func TestBrokenAnnotationsAreCountedAndDropped(t *testing.T) {
	answer := block("hackl-annotations", "[{ not valid json") + "\n" + block("hackl-annotations",
		`[{"uri":"file:///a.ts","message":"","startLine":1},`,
		` {"uri":"file:///a.ts","message":"ok","startLine":5,"endLine":4},`,
		` {"uri":"file:///a.ts","message":"ok","startLine":1.5},`,
		` {"message":"no uri","startLine":1}]`)
	got := ParseAnnotations(answer, nil)
	if got.Blocks != 2 || got.ParseErrors != 1 || len(got.Items) != 0 || got.Dropped != 5 {
		t.Errorf("%+v", got)
	}
}

func TestAnnotationsMustLieInTheTargetsTheModelWasGiven(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/src/changed.ts b/src/changed.ts",
		"--- a/src/changed.ts",
		"+++ b/src/changed.ts",
		"@@ -1,2 +1,20 @@",
		"+y",
		"diff --git a/src/deleted.ts b/src/deleted.ts",
		"--- a/src/deleted.ts",
		"+++ /dev/null",
		"@@ -1,2 +0,0 @@",
		"-gone",
	}, "\n")
	targets := []Target{
		{ID: "src", Kind: "source-range", URI: "file:///repo/a.ts", StartLine: 10, EndLine: 20},
		{ID: "staged", Kind: "staged-changes", WorkspaceRoot: "/repo", Files: []string{"src/changed.ts", "src/deleted.ts"}, Diff: diff},
		{ID: "plain", Kind: "commit", WorkspaceRoot: "/other", Files: []string{"b.ts"}},
	}
	answer := block("hackl-annotations",
		`[{"uri":"file:///repo/a.ts","startLine":12,"endLine":13,"message":"in range"},`,
		` {"uri":"file:///repo/a.ts","startLine":999999,"endLine":1000000,"message":"outside the range"},`,
		` {"uri":"file:///repo/src/changed.ts","startLine":3,"endLine":4,"message":"in a hunk"},`,
		` {"uri":"file:///repo/src/changed.ts","startLine":4,"endLine":1000,"message":"past the hunk"},`,
		` {"uri":"file:///other/b.ts","startLine":500,"message":"diff without hunks"},`,
		` {"uri":"file:///outside.ts","startLine":1,"message":"no target"}]`)
	got := ParseAnnotations(answer, targets)
	var ids []string
	for _, a := range got.Items {
		ids = append(ids, a.TargetID)
	}
	if strings.Join(ids, ",") != "src,staged,plain" || got.Dropped != 3 {
		t.Errorf("%+v", got)
	}
}
