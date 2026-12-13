// Package tools holds the agent's tools: their requests as the model writes
// them, their schemas, and the code that runs them in a workspace.
package tools

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/computor-org/hackl/internal/edit"
)

// Call is one tool call as the model made it, natively or as text.
type Call struct {
	// ID pairs a native call with its result; empty for text calls.
	ID   string
	Name string
	Args map[string]any
}

// Result is what a tool returns to the model.
type Result struct {
	OK      bool
	Content string
	// Images for the model to look at (data URLs), sent with the result.
	Images []string
}

// Fail is a failed Result.
func Fail(format string, a ...any) Result { return Result{Content: fmt.Sprintf(format, a...)} }

// Built-in tool names.
const (
	ReadFile    = "read_file"
	ReplaceText = "replace_text"
	CreateFile  = "create_file"
	SearchFiles = "search_files"
	RunCommand  = "bash"
	ReadSkill   = "read_skill"
)

// Builtin reports whether name is a built-in tool.
func Builtin(name string) bool {
	switch name {
	case ReadFile, ReplaceText, CreateFile, SearchFiles, RunCommand, ReadSkill:
		return true
	}
	return false
}

var aliases = map[string]string{
	"read": ReadFile, "readFile": ReadFile, "search": SearchFiles, "grep": SearchFiles,
	"replace": ReplaceText, "edit": ReplaceText, "write": CreateFile, "write_file": CreateFile,
	"new_file": CreateFile, "create": CreateFile, "run": RunCommand, "command": RunCommand,
	"run_command": RunCommand, "shell": RunCommand, "exec_command": RunCommand,
}

// Normalize maps the names models borrow from other agents to Hackl's.
func Normalize(name string) string {
	name = strings.TrimSpace(name)
	if a, ok := aliases[name]; ok {
		return a
	}
	return name
}

// Typed requests, decoded from Call.Args with the aliases models use.

type ReadFileRequest struct {
	Path       string
	Start, End int
}

type ReplaceTextRequest struct {
	Path  string
	Hunks []edit.Hunk
}

type CreateFileRequest struct {
	Path    string
	Content string
}

type SearchFilesRequest struct {
	Query, Glob string
	MaxResults  int
}

type RunCommandRequest struct {
	Cmd       string
	Args      []string
	TimeoutMS int
}

type ReadSkillRequest struct {
	Skill, File string
}

// str returns the first value that is a string (trimmed) or number.
func str(args map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		switch v := args[k].(type) {
		case string:
			return strings.TrimSpace(v), true
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64), true
		}
	}
	return "", false
}

// raw returns the first string value untrimmed: edit text keeps its
// whitespace, since indentation and trailing newlines are part of the change.
func raw(args map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if s, ok := args[k].(string); ok {
			return s, true
		}
	}
	return "", false
}

func positive(v any) int {
	switch n := v.(type) {
	case float64:
		if n >= 1 && n == math.Trunc(n) {
			return int(n)
		}
	case string:
		if i, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && i >= 1 {
			return i
		}
	}
	return 0
}

func first(args map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := args[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func bounded(v any, max int) int { return min(positive(v), max) }

// DecodeReadFile decodes read_file arguments.
func DecodeReadFile(a map[string]any) (ReadFileRequest, error) {
	path, ok := str(a, "path", "file", "filepath")
	if !ok || path == "" {
		return ReadFileRequest{}, fmt.Errorf("read_file needs a path")
	}
	start := positive(first(a, "offset", "start_line", "start", "line"))
	end := positive(first(a, "end_line", "end"))
	if limit := positive(a["limit"]); limit > 0 {
		end = max(start, 1) + limit - 1
	}
	return ReadFileRequest{Path: path, Start: start, End: end}, nil
}

// DecodeReplaceText decodes one hunk or an "edits" list.
func DecodeReplaceText(a map[string]any) (ReplaceTextRequest, error) {
	path, ok := str(a, "path", "file", "filepath")
	if !ok || path == "" {
		return ReplaceTextRequest{}, fmt.Errorf("replace_text needs a path")
	}
	hunk := func(m map[string]any) (edit.Hunk, bool) {
		old, ok1 := raw(m, "old_text", "old", "find", "search")
		new, ok2 := raw(m, "new_text", "new", "replace", "replacement")
		return edit.Hunk{Old: old, New: new}, ok1 && ok2 && strings.TrimSpace(old) != ""
	}
	if list, ok := a["edits"].([]any); ok {
		var hunks []edit.Hunk
		for _, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				return ReplaceTextRequest{}, fmt.Errorf("each edit needs old_text and new_text")
			}
			h, ok := hunk(m)
			if !ok {
				return ReplaceTextRequest{}, fmt.Errorf("each edit needs a non-empty old_text and a new_text")
			}
			hunks = append(hunks, h)
		}
		if len(hunks) == 0 {
			return ReplaceTextRequest{}, fmt.Errorf("edits is empty")
		}
		return ReplaceTextRequest{Path: path, Hunks: hunks}, nil
	}
	h, ok := hunk(a)
	if !ok {
		return ReplaceTextRequest{}, fmt.Errorf("replace_text needs a non-empty old_text and a new_text")
	}
	return ReplaceTextRequest{Path: path, Hunks: []edit.Hunk{h}}, nil
}

// DecodeCreateFile decodes create_file; content is the whole new file.
func DecodeCreateFile(a map[string]any) (CreateFileRequest, error) {
	path, ok := str(a, "path", "file", "filepath")
	if !ok || path == "" {
		return CreateFileRequest{}, fmt.Errorf("create_file needs a path")
	}
	content, ok := raw(a, "content", "text", "body")
	if !ok {
		return CreateFileRequest{}, fmt.Errorf("create_file needs content")
	}
	return CreateFileRequest{Path: path, Content: content}, nil
}

// DecodeSearchFiles decodes search_files; a glob alone lists files.
func DecodeSearchFiles(a map[string]any) (SearchFilesRequest, error) {
	q, _ := str(a, "query", "pattern", "text", "term", "q")
	g, _ := str(a, "glob", "path", "files")
	if q == "" && g == "" {
		return SearchFilesRequest{}, fmt.Errorf("search_files needs a query or a glob")
	}
	return SearchFilesRequest{Query: q, Glob: g, MaxResults: bounded(a["max_results"], 50)}, nil
}

// timeoutMS reads timeout in seconds, as most agents name it, or timeout_ms.
func timeoutMS(a map[string]any) int {
	if s := positive(a["timeout"]); s > 0 {
		return min(s*1000, 600000)
	}
	return bounded(a["timeout_ms"], 600000)
}

var shellish = regexp.MustCompile("[\"'`$\\\\|&;<>(){}*?~#]")

// DecodeRunCommand decodes the shell tool's call. Models often write "git commit -m"
// into cmd: plain words run as the argv they mean, and anything shell-like
// stays whole for the policy to judge.
func DecodeRunCommand(a map[string]any) (RunCommandRequest, error) {
	cmd, ok := str(a, "cmd", "command")
	if !ok || cmd == "" {
		// Codex and others send argv as a list.
		if list, ok := a["command"].([]any); ok && len(list) > 0 {
			words, err := stringArgs(list)
			if err != nil {
				return RunCommandRequest{}, err
			}
			if len(words) >= 3 && (words[0] == "bash" || words[0] == "sh" || words[0] == "/bin/sh" || words[0] == "/bin/bash") && (words[1] == "-c" || words[1] == "-lc") {
				return RunCommandRequest{Cmd: words[2], TimeoutMS: timeoutMS(a)}, nil
			}
			return RunCommandRequest{Cmd: words[0], Args: words[1:], TimeoutMS: timeoutMS(a)}, nil
		}
		return RunCommandRequest{}, fmt.Errorf("bash needs a command")
	}
	var args []string
	switch v := a["args"].(type) {
	case nil:
	case string:
		args = SplitArgs(v)
	case []any:
		var err error
		if args, err = stringArgs(v); err != nil {
			return RunCommandRequest{}, err
		}
	default:
		return RunCommandRequest{}, fmt.Errorf("args must be a list of strings")
	}
	words := strings.Fields(cmd)
	req := RunCommandRequest{Cmd: cmd, Args: args, TimeoutMS: timeoutMS(a)}
	if len(words) > 1 && !shellish.MatchString(cmd) {
		req.Cmd, req.Args = words[0], append(words[1:], args...)
	}
	return req, nil
}

func stringArgs(list []any) ([]string, error) {
	out := make([]string, 0, len(list))
	for _, item := range list {
		switch v := item.(type) {
		case string:
			out = append(out, v)
		case float64:
			out = append(out, strconv.FormatFloat(v, 'f', -1, 64))
		default:
			return nil, fmt.Errorf("args must be a list of strings")
		}
	}
	return out, nil
}

var argPattern = regexp.MustCompile(`"([^"\\]*(?:\\.[^"\\]*)*)"|'([^'\\]*(?:\\.[^'\\]*)*)'|\S+`)
var argEscape = regexp.MustCompile(`\\(["'\\])`)

// SplitArgs splits an args string the way a model means it.
func SplitArgs(s string) []string {
	var out []string
	for _, m := range argPattern.FindAllStringSubmatch(s, -1) {
		w := m[0]
		if m[1] != "" || strings.HasPrefix(m[0], `"`) {
			w = m[1]
		} else if m[2] != "" || strings.HasPrefix(m[0], "'") {
			w = m[2]
		}
		out = append(out, argEscape.ReplaceAllString(w, "$1"))
	}
	return out
}

// DecodeReadSkill decodes read_skill.
func DecodeReadSkill(a map[string]any) (ReadSkillRequest, error) {
	s, _ := str(a, "skill", "skill_name", "id", "name_of_skill")
	if s == "" {
		return ReadSkillRequest{}, fmt.Errorf("read_skill needs a skill name")
	}
	f, _ := str(a, "file", "path")
	return ReadSkillRequest{Skill: s, File: f}, nil
}

// Summary is the one-line form of a call for progress and approvals.
func (c Call) Summary() string {
	switch c.Name {
	case ReadFile, ReplaceText, CreateFile:
		p, _ := str(c.Args, "path", "file", "filepath")
		return p
	case SearchFiles:
		q, _ := str(c.Args, "query", "pattern", "text", "term", "q")
		if q == "" {
			q, _ = str(c.Args, "glob")
		}
		return q
	case RunCommand:
		r, err := DecodeRunCommand(c.Args)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(r.Cmd + " " + strings.Join(r.Args, " "))
	case ReadSkill:
		r, _ := DecodeReadSkill(c.Args)
		return strings.TrimSpace(r.Skill + " " + r.File)
	}
	return ""
}

// Signature identifies identical calls.
func (c Call) Signature() string {
	b, _ := json.Marshal(c.Args)
	return c.Name + " " + string(b)
}
