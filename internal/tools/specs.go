package tools

import "github.com/computor-org/hackl/internal/chat"

func obj(required []string, props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

// fewArguments bounds the tools without free text: a path, a query or a
// skill name never comes near it, a call that repeats one key does.
const fewArguments = 1000

func prop(kind, desc string) map[string]any { return map[string]any{"type": kind, "description": desc} }

var (
	readFileSpec = chat.ToolSpec{Name: ReadFile, MaxArguments: fewArguments,
		Description: "Read a text file as numbered lines, as many as fit the size limit unless end_line is given, list a folder's entries (folders end with /), look at an image, or read a PDF's pages as text.",
		Parameters: obj([]string{"path"}, map[string]any{
			"path":       prop("string", "Path relative to the workspace root."),
			"start_line": prop("integer", "First line, 1-based. For a PDF, the first page."),
			"end_line":   prop("integer", "Last line. For a PDF, the last page."),
		})}
	searchSpec = chat.ToolSpec{Name: SearchFiles, MaxArguments: fewArguments,
		Description: "Find files and lines. query matches file names and line text, case-insensitively, or as a regular expression when it looks like one. An empty query with a glob lists files.",
		Parameters: obj(nil, map[string]any{
			"query":       prop("string", "Text or regular expression to find."),
			"glob":        prop("string", "Files to search, e.g. **/*.f90 or src/**/*.{ts,js}."),
			"max_results": prop("integer", "Maximum results, at most 50."),
		})}
	// One shape only, so a call cannot mix the top-level and the list form.
	replaceSpec = chat.ToolSpec{Name: ReplaceText,
		Description: "Replace text in an existing file. Each old_text must match one place; indentation and trailing-space differences are tolerated. All changes to one file go in one call, applied in order and all or nothing.",
		Parameters: obj([]string{"path", "edits"}, map[string]any{
			"path": prop("string", "Path relative to the workspace root."),
			"edits": map[string]any{"type": "array", "description": "Replacements in this file.",
				"items": obj([]string{"old_text", "new_text"}, map[string]any{
					"old_text": prop("string", "Exact current text, with enough lines to be unique."),
					"new_text": prop("string", "Replacement text.")})},
		})}
	createSpec = chat.ToolSpec{Name: CreateFile,
		Description: "Write a file with its whole content, parent folders included. An existing file is replaced when it has at most 400 lines or was written by create_file in this session.",
		Parameters: obj([]string{"path", "content"}, map[string]any{
			"path":    prop("string", "Path relative to the workspace root."),
			"content": prop("string", "The complete file text."),
		})}
	commandSpec = chat.ToolSpec{Name: RunCommand,
		Description: "Run a command in the workspace root and return its exit code and output (head and tail of long output). cmd may be a plain command line chained with &&, ||, ; and | and redirected to files.",
		Parameters: obj([]string{"cmd"}, map[string]any{
			"cmd":        prop("string", "The command, or a whole command line such as cd build && make -j4."),
			"args":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments, when cmd is a single program."},
			"timeout_ms": prop("integer", "Timeout in milliseconds, default 120000, at most 600000."),
		})}
	yoloCommandSpec = chat.ToolSpec{Name: RunCommand,
		Description: "Run any shell command line in the workspace root, without policy or approval, and return its exit code and output.",
		Parameters:  commandSpec.Parameters}
	skillSpec = chat.ToolSpec{Name: ReadSkill, MaxArguments: fewArguments,
		Description: "Load a skill's instructions, or a file the skill refers to.",
		Parameters: obj([]string{"skill"}, map[string]any{
			"skill": prop("string", "Skill name from the list of skills."),
			"file":  prop("string", "A file the skill names, relative to its folder."),
		})}
)

// Specs lists the built-in tools a mode offers.
func Specs(edits, commands, yolo, skills bool) []chat.ToolSpec {
	specs := []chat.ToolSpec{readFileSpec, searchSpec}
	if edits {
		specs = append(specs, replaceSpec, createSpec)
	}
	if commands {
		if yolo {
			specs = append(specs, yoloCommandSpec)
		} else {
			specs = append(specs, commandSpec)
		}
	}
	if skills {
		specs = append(specs, skillSpec)
	}
	return specs
}

// ReadOnly reports tools that change nothing, which may run concurrently.
func ReadOnly(name string) bool {
	return name == ReadFile || name == SearchFiles || name == ReadSkill
}
