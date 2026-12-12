package tools

import (
	"encoding/json"
	"regexp"
	"strings"
)

// The text protocol: a model without native tool calls writes
// HACKL_TOOL {"name": ..., ...args}. Models trained on other agents sometimes
// answer in those agents' markup instead; the common forms are read as the
// same call rather than shown to the user as raw markup.

const textPrefix = "HACKL_TOOL"

var foreignMarkers = regexp.MustCompile(`<tool_call>|<tool_use\b|<tool_name>|<function=[\w.-]+>`)

// ContainsToolCall reports text that tries to call a tool, valid or not.
func ContainsToolCall(content string) bool {
	return regexp.MustCompile(`\bHACKL_TOOL\b`).MatchString(content) || foreignMarkers.MatchString(content)
}

// OpenToolCall matches a call that may still be streaming.
var OpenToolCall = regexp.MustCompile(`HACKL_TOOL|<tool_call>|<function=|<tool_use>`)

// ParseText reads every tool call in an answer, in order. known decides which
// names count; unknown names are dropped.
func ParseText(content string, known func(string) bool) []Call {
	var calls []Call
	rest := content
	for {
		i := strings.Index(rest, textPrefix)
		if i < 0 {
			break
		}
		start := strings.IndexByte(rest[i+len(textPrefix):], '{')
		if start < 0 {
			break
		}
		start += i + len(textPrefix)
		end := balancedEnd(rest, start)
		if end < 0 {
			break
		}
		if c, ok := callFromJSON(rest[start:end+1], known); ok {
			calls = append(calls, c)
		}
		rest = rest[end+1:]
	}
	if len(calls) > 0 {
		return calls
	}
	if js := foreignJSON(content); js != "" {
		if c, ok := callFromJSON(js, known); ok {
			return []Call{c}
		}
	}
	return nil
}

func callFromJSON(text string, known func(string) bool) (Call, bool) {
	var payload map[string]any
	if json.Unmarshal([]byte(text), &payload) != nil {
		return Call{}, false
	}
	name, _ := payload["name"].(string)
	name = Normalize(name)
	if name == "" || !known(name) {
		return Call{}, false
	}
	delete(payload, "name")
	return Call{Name: name, Args: payload}, true
}

var (
	hermesCall = regexp.MustCompile(`(?s)<tool_call>\s*(\{.*?\})\s*</tool_call>`)
	taggedCall = regexp.MustCompile(`(?s)<tool_name>\s*([\w.-]+)\s*</tool_name>.*?<(args|arguments|parameters|input)>\s*(\{.*?\})\s*</(?:args|arguments|parameters|input)>`)
	xmlCall    = regexp.MustCompile(`(?s)<function=([\w.-]+)>(.*?)(?:</function>|</tool_call>|$)`)
	xmlParam   = regexp.MustCompile(`(?s)<parameter=([\w.-]+)>\n?(.*?)\n?</parameter>`)
	jsonish    = regexp.MustCompile(`^[\[{\d-]`)
)

// foreignJSON returns the call as HACKL_TOOL JSON, or "".
func foreignJSON(content string) string {
	if m := hermesCall.FindStringSubmatch(content); m != nil {
		var payload map[string]any
		if json.Unmarshal([]byte(m[1]), &payload) != nil {
			return ""
		}
		name, ok := payload["name"].(string)
		if !ok {
			return ""
		}
		args := first(payload, "arguments", "parameters", "args")
		if s, ok := args.(string); ok {
			var parsed map[string]any
			json.Unmarshal([]byte(s), &parsed)
			args = parsed
		}
		m, _ := args.(map[string]any)
		return merged(name, m)
	}
	if m := taggedCall.FindStringSubmatch(content); m != nil {
		var args map[string]any
		if json.Unmarshal([]byte(m[3]), &args) != nil {
			return ""
		}
		return merged(m[1], args)
	}
	if m := xmlCall.FindStringSubmatch(content); m != nil {
		args := map[string]any{}
		for _, p := range xmlParam.FindAllStringSubmatch(m[2], -1) {
			args[p[1]] = parameterValue(p[2])
		}
		if len(args) > 0 {
			return merged(m[1], args)
		}
	}
	// HACKL_TOOL JSON wrapped in someone else's markup.
	for start := strings.IndexByte(content, '{'); start >= 0; {
		end := balancedEnd(content, start)
		if end < 0 {
			return ""
		}
		var v map[string]any
		if json.Unmarshal([]byte(content[start:end+1]), &v) == nil {
			if _, ok := v["name"].(string); ok {
				return content[start : end+1]
			}
			return ""
		}
		next := strings.IndexByte(content[start+1:], '{')
		if next < 0 {
			break
		}
		start += next + 1
	}
	return ""
}

func merged(name string, args map[string]any) string {
	out := map[string]any{}
	for k, v := range args {
		out[k] = v
	}
	out["name"] = name
	b, _ := json.Marshal(out)
	return string(b)
}

// parameterValue: Qwen3-Coder writes arrays and numbers as JSON and text as is.
func parameterValue(raw string) any {
	t := strings.TrimSpace(raw)
	if jsonish.MatchString(t) || t == "true" || t == "false" {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			return v
		}
	}
	return raw
}

func balancedEnd(text string, start int) int {
	depth, inString := 0, false
	for i := start; i < len(text); i++ {
		c := text[i]
		if inString {
			if c == '\\' {
				i++
			} else if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

var stripPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?s)<tool_call>.*?(?:</tool_call>|$)`),
	regexp.MustCompile(`(?s)<tool_use>.*?(?:</tool_use>|$)`),
	regexp.MustCompile(`(?s)<function=.*?(?:</function>|$)`),
}

// StripToolCalls removes calls in every format the parser reads, for an
// answer that must not end in a call the turn will not run.
func StripToolCalls(content string) string {
	for {
		i := strings.Index(content, textPrefix)
		if i < 0 {
			break
		}
		start := strings.IndexByte(content[i:], '{')
		end := -1
		if start >= 0 {
			end = balancedEnd(content, i+start)
		}
		if end < 0 {
			content = content[:i]
			break
		}
		content = content[:i] + content[end+1:]
	}
	for _, p := range stripPatterns {
		content = p.ReplaceAllString(content, "")
	}
	return strings.TrimSpace(content)
}

// ResultText is a tool result in the text protocol.
func ResultText(c Call, r Result) string {
	status := "ok"
	if !r.OK {
		status = "error"
	}
	lines := []string{"HACKL_TOOL_RESULT " + c.Name + " " + status}
	if p, ok := str(c.Args, "path"); ok && (c.Name == ReadFile || c.Name == ReplaceText || c.Name == CreateFile) {
		lines = append(lines, "path: "+p)
	}
	return strings.Join(append(lines, "", r.Content), "\n")
}
