package prompt

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Annotation is a review comment an answer anchors to lines of a file.
type Annotation struct {
	URI       string `json:"uri"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Severity  string `json:"severity"`
	Message   string `json:"message"`
	Rationale string `json:"rationale,omitempty"`
	// TargetID names the basket target the lines lie in.
	TargetID string `json:"targetId,omitempty"`
}

// Annotations are an answer's valid annotations and counts of the rest.
type Annotations struct {
	Items       []Annotation `json:"items"`
	Blocks      int          `json:"blocks"`
	ParseErrors int          `json:"parseErrors"`
	Dropped     int          `json:"dropped"`
}

// Older prompts asked for hackl-review and review blocks.
var (
	annotationBlock = regexp.MustCompile("```(?:hackl-annotations|hackl-review|review)\\s*([\\s\\S]*?)```")
	languageLine    = regexp.MustCompile(`(?i)^(?:json|javascript|js)\s*\r?\n`)
	hunkHeader      = regexp.MustCompile(`\+(\d+)(?:,(\d+))?`)
)

// ParseAnnotations reads an answer's annotation blocks. With targets, an
// annotation counts only within one of them, so a model cannot comment on
// code the user did not hand it; without targets every valid range counts.
func ParseAnnotations(answer string, targets []Target) Annotations {
	out := Annotations{Items: []Annotation{}}
	defaultURI := ""
	for _, t := range targets {
		if (t.Kind == "source-range" || t.Kind == "markdown-section") && t.URI != "" {
			defaultURI = t.URI
			break
		}
	}
	for _, m := range annotationBlock.FindAllStringSubmatch(answer, -1) {
		out.Blocks++
		items, ok := annotationItems(m[1])
		if !ok {
			out.ParseErrors++
			out.Dropped++
			continue
		}
		for _, raw := range items {
			a, ok := annotationFrom(raw, defaultURI)
			if ok && len(targets) > 0 {
				a.TargetID = targetFor(a, targets)
				ok = a.TargetID != ""
			}
			if !ok {
				out.Dropped++
				continue
			}
			out.Items = append(out.Items, a)
		}
	}
	return out
}

// annotationItems decodes a block, also when a local model wrapped the JSON
// in a language line, prose or an {"annotations": [...]} object.
func annotationItems(block string) ([]any, bool) {
	trimmed := strings.TrimSpace(block)
	bare := strings.TrimSpace(languageLine.ReplaceAllString(trimmed, ""))
	for _, candidate := range []string{trimmed, bare, jsonValue(bare)} {
		var v any
		if candidate == "" || json.Unmarshal([]byte(candidate), &v) != nil {
			continue
		}
		if list, ok := v.([]any); ok {
			return list, true
		}
		if obj, ok := v.(map[string]any); ok {
			if list, ok := obj["annotations"].([]any); ok {
				return list, true
			}
		}
		return []any{v}, true
	}
	return nil, false
}

// jsonValue is the outermost array or object in text.
func jsonValue(text string) string {
	start := strings.IndexAny(text, "[{")
	if start < 0 {
		return ""
	}
	end := strings.LastIndex(text, map[byte]string{'[': "]", '{': "}"}[text[start]])
	if end <= start {
		return ""
	}
	return text[start : end+1]
}

func annotationFrom(raw any, defaultURI string) (Annotation, bool) {
	m, ok := raw.(map[string]any)
	if !ok {
		return Annotation{}, false
	}
	a := Annotation{URI: defaultURI, Severity: "note"}
	if uri, ok := m["uri"].(string); ok {
		a.URI = uri
	}
	a.Message, _ = m["message"].(string)
	a.Message = strings.TrimSpace(a.Message)
	a.Rationale, _ = m["rationale"].(string)
	if s, ok := m["severity"].(string); ok {
		switch s = strings.ToLower(s); s {
		case "blocking", "warning", "suggestion", "note":
			a.Severity = s
		}
	}
	start, okStart := lineNumber(m, "startLine", "start_line", "line")
	end, okEnd := lineNumber(m, "endLine", "end_line")
	if !okEnd {
		end, okEnd = start, okStart
	}
	a.StartLine, a.EndLine = start, end
	valid := a.URI != "" && a.Message != "" && okStart && okEnd && start >= 1 && end >= start
	return a, valid
}

// lineNumber is the first of keys present, as a whole number.
func lineNumber(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		switch v := m[k].(type) {
		case float64:
			return int(v), v == math.Trunc(v)
		case string:
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return n, err == nil
		case nil:
			continue
		default:
			return 0, false
		}
	}
	return 0, false
}

// targetFor names the target an annotation lies in: a source range or
// section around its lines, or a diff with its file and, when the diff
// shows hunks for it, inside one of them.
func targetFor(a Annotation, targets []Target) string {
	for _, t := range targets {
		if (t.Kind == "source-range" || t.Kind == "markdown-section") && t.URI == a.URI && t.StartLine <= a.StartLine && t.EndLine >= a.EndLine {
			return t.ID
		}
	}
	for _, t := range targets {
		if (t.Kind == "staged-changes" || t.Kind == "commit") && inDiff(a, t) {
			return t.ID
		}
	}
	return ""
}

func inDiff(a Annotation, t Target) bool {
	known := false
	for _, f := range t.Files {
		known = known || fileURI(t.WorkspaceRoot, f) == a.URI
	}
	if !known {
		return false
	}
	ranges := hunkRanges(t.WorkspaceRoot, t.Diff)
	inside := len(ranges) == 0
	for _, r := range ranges {
		inside = inside || (r.URI == a.URI && r.StartLine <= a.StartLine && r.EndLine >= a.EndLine)
	}
	return inside
}

// hunkRanges are the new-side line ranges of a unified diff's hunks.
func hunkRanges(root, diff string) []Annotation {
	var out []Annotation
	uri := ""
	for _, line := range strings.Split(diff, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if file, ok := strings.CutPrefix(line, "+++ "); ok {
			file = strings.TrimSpace(file)
			uri = ""
			if file != "/dev/null" {
				if strings.HasPrefix(file, "a/") || strings.HasPrefix(file, "b/") {
					file = file[2:]
				}
				uri = fileURI(root, file)
			}
			continue
		}
		if uri == "" || !strings.HasPrefix(line, "@@ ") {
			continue
		}
		m := hunkHeader.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		start, _ := strconv.Atoi(m[1])
		count := 1
		if m[2] != "" {
			count, _ = strconv.Atoi(m[2])
		}
		if count >= 1 {
			out = append(out, Annotation{URI: uri, StartLine: start, EndLine: start + count - 1})
		}
	}
	return out
}
