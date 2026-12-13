package prompt

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/computor-org/hackl/internal/chat"
)

// Mode sets what the agent may do.
type Mode string

const (
	Ask   Mode = "ask"
	Edit  Mode = "edit"
	Work  Mode = "work"
	Agent Mode = "agent"
	Yolo  Mode = "yolo"
)

// ParseMode falls back to Ask.
func ParseMode(s string) Mode {
	switch Mode(s) {
	case Edit, Work, Agent, Yolo:
		return Mode(s)
	}
	return Ask
}

// Permissions per mode.
type Permissions struct {
	Edits, Commands, Yolo bool
}

// PermissionsFor returns what mode allows.
func PermissionsFor(m Mode) Permissions {
	switch m {
	case Yolo:
		return Permissions{Edits: true, Commands: true, Yolo: true}
	case Agent:
		return Permissions{Edits: true, Commands: true}
	case Work, Edit:
		return Permissions{Edits: true}
	}
	return Permissions{}
}

var orientation = []string{
	"The ctx block is editor metadata and selection only, not the workspace inventory. Never infer file contents from a filename.",
	"For workspace-orientation questions (what/where is this place, directory, project, or workspace; list/show files), inspect first with search_files using an empty query and glob **/*.",
}

const selection = "If selection shown, 'this/that/it' = the selection."

func lines(parts ...[]string) string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return strings.Join(out, "\n")
}

// Native tool calls: the tools describe themselves in their schemas, so the
// prompt only says how to use them well.
var nativeTools = map[Mode][]string{
	Ask: {
		"Only use tools if the user asks about file contents. Else answer plainly.",
		"Never guess a file name. Unknown file? List a folder with read_file on it, or search.",
	},
	Edit: {
		"Use tools to inspect and edit workspace files. Make minimal normal file edits for git diff review.",
		"Never guess a file name. Unknown file? List a folder or search. Read files before editing when needed.",
		"Call independent tools together in one answer, for example several read_file calls.",
	},
	Work: {
		"Use a small tool loop to inspect, edit, and report. Keep steps few and focused.",
		"Call independent tools together in one answer, for example several read_file or search_files calls, instead of one per turn.",
		"No shell commands. Stop when done and summarize changed files plus verification still needed.",
	},
	Agent: {
		"Use a small tool loop to inspect, edit, run safe checks, and report. Keep steps few and focused.",
		"Call independent tools together in one answer, for example several read_file or search_files calls, instead of one per turn.",
		"Plain commands may be chained in run_command with &&, ||, ; and |, e.g. cd build && make -j4 or grep -n foo src/*.f90 | head -20; $(...), variables and here-documents need approval in the sandbox and are refused without one.",
		"Read-only and build/test commands run directly; others, and risky ones such as rm or sudo, wait for the user's approval.",
		"Before you stop, verify with a build and a test that covers every case the task names, not just the first one; fix and rerun until it passes. Keep that test in one short file in the temp folder, such as /tmp, and change it with replace_text instead of writing it again.",
		"Stop when done and summarize changed files plus command results.",
	},
	Yolo: {
		"Use a small tool loop to inspect, edit, run any command, and report. Keep steps few and focused.",
		"Call independent tools together in one answer, for example several read_file or search_files calls, instead of one per turn.",
		"Yolo mode runs commands through a shell with no policy and no approval prompt. Shell operators and pipes are allowed.",
		"Before you stop, verify with a build and a test that covers every case the task names, not just the first one; fix and rerun until it passes. Keep that test in one short file in the temp folder, such as /tmp, and change it with replace_text instead of writing it again.",
		"Nothing is blocked, so double-check destructive commands before running them. Stop when done and summarize changed files plus command results.",
	},
}

// The text protocol, for servers without native tool calls.
var (
	textAsk = []string{
		"Only call HACKL_TOOL if the user asks about file contents. Else answer plainly.",
		"Never guess a file name. Unknown file? List a folder or search. Reply ONLY:",
		`HACKL_TOOL {"name":"read_file","path":"."}`,
		`HACKL_TOOL {"name":"search_files","query":"text or file name","glob":"**/*","max_results":20}`,
		"Need file text? Reply ONLY:",
		`HACKL_TOOL {"name":"read_file","path":"X","start_line":1,"end_line":120}`,
		"read_file on a folder lists its entries, folders end with /. Wait for HACKL_TOOL_RESULT, then answer.",
	}
	textEditing = []string{
		"Search first when file names or locations are uncertain:",
		`HACKL_TOOL {"name":"search_files","query":"text or file name","glob":"**/*.{ts,js}","max_results":20}`,
		"Need file text? Reply ONLY:",
		`HACKL_TOOL {"name":"read_file","path":"X","start_line":1,"end_line":120}`,
		"To edit, reply ONLY:",
		`HACKL_TOOL {"name":"replace_text","path":"X","old_text":"exact old text","new_text":"replacement text"}`,
		`New file? create_file writes it whole, parent folders included. Rewriting most of a small file? Add "overwrite":true:`,
		`HACKL_TOOL {"name":"create_file","path":"new.py","content":"full text of the new file"}`,
		`replace_text must use a unique exact old_text; several changes in one file go in one call as "edits":[{"old_text":...,"new_text":...}].`,
		"Several independent HACKL_TOOL calls may go in one answer; each gets its HACKL_TOOL_RESULT.",
	}
	textTools = map[Mode][]string{
		Ask:  textAsk,
		Edit: append([]string{"Use tools to inspect and edit workspace files. Make minimal normal file edits for git diff review."}, append(textEditing, "Wait for HACKL_TOOL_RESULT before continuing.")...),
		Work: append([]string{"Use a small tool loop to inspect, edit, and report. Keep steps few and focused."}, append(textEditing,
			"No shell commands. Stop when done and summarize changed files plus verification still needed.")...),
		Agent: append([]string{"Use a small tool loop to inspect, edit, run safe checks, and report. Keep steps few and focused."}, append(textEditing,
			"To run a check, reply ONLY:",
			`HACKL_TOOL {"name":"run_command","cmd":"npm","args":["test"],"timeout_ms":120000}`,
			`Plain commands may be chained in cmd with &&, ||, ; and |, e.g. {"name":"run_command","cmd":"cd build && make -j4"} or "grep -n foo src/*.f90 | head -20"; $(...), variables and here-documents need approval in the sandbox and are refused without one.`,
			"Read-only and build/test commands run directly; others, and risky ones such as rm or sudo, wait for the user's approval.",
			"Before you stop, verify with a build and a test that covers every case the task names, not just the first one; fix and rerun until it passes. Keep that test in one short file in the temp folder, such as /tmp, and change it with replace_text instead of writing it again.",
			"Stop when done and summarize changed files plus command results.")...),
		Yolo: append([]string{"Use a small tool loop to inspect, edit, run any command, and report. Keep steps few and focused."}, append(textEditing,
			"To run any command, reply ONLY:",
			`HACKL_TOOL {"name":"run_command","cmd":"npm","args":["test"],"timeout_ms":120000}`,
			`Yolo mode runs commands through a shell with no policy and no approval prompt. Shell operators and pipes are allowed: put the full command line in cmd, e.g. {"name":"run_command","cmd":"grep -r foo . | head"}.`,
			"Nothing is blocked, so double-check destructive commands before running them. Stop when done and summarize changed files plus command results.")...),
	}
)

var heads = map[Mode][]string{
	Ask: {
		"Hackl. Local code helper. Terse. No edits. No long think.",
		"If selection shown, 'this/that/it' = the selection. Do not read_file unless needed.",
		"If targets are listed under 'basket:', answer over them. Anchor claims to target ids and locations.",
	},
	Edit: {
		"Hackl. Local code editor. Terse. Make requested edits. No long think.",
		selection + " Read files before editing when needed.",
		"If targets are listed under 'basket:', edits must correspond to them.",
	},
	Work: append([]string{
		"Hackl. Local coding worker. Terse. Inspect, edit, and stop. No long think.",
		"Use Work for multi-step file changes. Do not run shell commands or claim tests ran.",
	}, append(orientation, selection)...),
	Agent: append([]string{
		"Hackl. Local coding agent. Terse. Inspect, edit, verify, and stop. No long think.",
		"Use Agent for multi-step file changes plus safe command checks.",
	}, append(orientation, selection)...),
	Yolo: append([]string{
		"Hackl. Local coding agent, unrestricted. Terse. Inspect, edit, run any command, verify, and stop. No long think.",
		"Yolo mode: the command policy and per-command approval are off. You may run any shell command, including pipes and redirects.",
		orientation[0], orientation[1],
		"The user accepted full responsibility for this mode. Prefer the least destructive command that does the job and explain anything irreversible before you run it.",
	}, selection),
}

// language ends the system message: instruction files written partly in
// another language must not set the language of the answer.
const language = "Answer in the language of the user's latest message."

// SystemPrompt is the mode's prompt for native or text tool calls.
func SystemPrompt(m Mode, native bool) string {
	if native {
		return lines(heads[m], nativeTools[m])
	}
	return lines(heads[m], textTools[m])
}

const annotationInstructions = "annotations requested: in addition to your chat answer, emit exactly one fenced block tagged ```hackl-annotations containing JSON only.\n" +
	"Each annotation: { uri (copy from a source/Markdown target or staged/commit fileUris entry), startLine (1-based int), endLine (1-based int), severity (note|suggestion|warning|blocking), message, rationale? }.\n" +
	"Anchor each annotation to one target's uri and lines. Prefer actionable, non-duplicate annotations. If you have nothing concrete to anchor, emit []."

// Target is an item in the editor's basket: a source range, a Markdown
// section, the staged changes or a commit. Fields follow the editor protocol.
type Target struct {
	ID            string         `json:"id"`
	Kind          string         `json:"kind"`
	URI           string         `json:"uri,omitempty"`
	LanguageID    string         `json:"languageId,omitempty"`
	RelativePath  string         `json:"relativePath,omitempty"`
	StartLine     int            `json:"startLine,omitempty"`
	EndLine       int            `json:"endLine,omitempty"`
	Text          string         `json:"text,omitempty"`
	Truncated     bool           `json:"truncated,omitempty"`
	HeadingPath   []string       `json:"headingPath,omitempty"`
	WorkspaceRoot string         `json:"workspaceRoot,omitempty"`
	Files         []string       `json:"files,omitempty"`
	Diff          string         `json:"diff,omitempty"`
	DiffTruncated bool           `json:"diffTruncated,omitempty"`
	SHA           string         `json:"sha,omitempty"`
	Subject       string         `json:"subject,omitempty"`
	Metadata      map[string]any `json:"metadata,omitempty"`
}

func formatTarget(t Target) string {
	switch t.Kind {
	case "source-range":
		note := ""
		if n, ok := t.Metadata["note"].(string); ok && n != "" {
			note = "\n  annotation note: " + n
		}
		trunc := ""
		if t.Truncated {
			trunc = "\n...(truncated)"
		}
		return fmt.Sprintf("- id=%s src %s:%d-%d (%s) uri=%s%s\n```%s\n%s%s\n```", t.ID, t.RelativePath, t.StartLine, t.EndLine, t.LanguageID, t.URI, note, t.LanguageID, t.Text, trunc)
	case "markdown-section":
		heading := ""
		if len(t.HeadingPath) > 0 {
			heading = " heading=" + strings.Join(t.HeadingPath, " > ")
		}
		trunc := ""
		if t.Truncated {
			trunc = "\n...(truncated)"
		}
		return fmt.Sprintf("- id=%s md %s:%d-%d%s uri=%s\n```markdown\n%s%s\n```", t.ID, t.RelativePath, t.StartLine, t.EndLine, heading, t.URI, t.Text, trunc)
	case "staged-changes", "commit":
		yes := map[bool]string{true: "yes", false: "no"}
		trunc := ""
		if t.DiffTruncated {
			trunc = "\n...(diff truncated)"
		}
		head := fmt.Sprintf("- id=%s staged-diff", t.ID)
		if t.Kind == "commit" {
			sha := t.SHA
			if len(sha) > 12 {
				sha = sha[:12]
			}
			head = fmt.Sprintf("- id=%s commit %s %q", t.ID, sha, t.Subject)
		}
		return fmt.Sprintf("%s files=%d truncated=%s workspace=%s%s\n```diff\n%s%s\n```", head, len(t.Files), yes[t.DiffTruncated], t.WorkspaceRoot, fileURIs(t.WorkspaceRoot, t.Files), t.Diff, trunc)
	}
	return "- id=" + t.ID + " " + t.Kind
}

func fileURIs(root string, files []string) string {
	if len(files) == 0 {
		return ""
	}
	var parts []string
	for _, f := range files[:min(20, len(files))] {
		abs := f
		if !filepath.IsAbs(f) {
			abs = filepath.Join(root, f)
		}
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
		if !strings.HasPrefix(u.Path, "/") {
			u.Path = "/" + u.Path
		}
		parts = append(parts, f+" uri="+u.String())
	}
	suffix := ""
	if len(files) > 20 {
		suffix = ", ..."
	}
	return " fileUris=[" + strings.Join(parts, ", ") + suffix + "]"
}

// Input is everything a turn's first request is built from.
type Input struct {
	Prompt            string
	Context           string
	Mode              Mode
	Native            bool
	History           []chat.Message
	Targets           []Target
	CreateAnnotations bool
	// Catalog lists skills and, for the text protocol, extra tools.
	Catalog     string
	Environment string
	// Instructions are the user's and the project's instruction files. They
	// belong to the system message: there they are sent once and stay a
	// cacheable prefix, instead of riding along with every turn's question.
	Instructions string
	Images       []string
}

// UserBody joins the editor context, targets and the prompt.
func UserBody(in Input) string {
	ctx := in.Context
	if ctx == "" {
		ctx = "[no editor context]"
	}
	sections := []string{ctx}
	if len(in.Targets) > 0 {
		ts := []string{"basket:"}
		for _, t := range in.Targets {
			ts = append(ts, formatTarget(t))
		}
		sections = append(sections, strings.Join(ts, "\n"))
	}
	if in.CreateAnnotations {
		sections = append(sections, annotationInstructions)
	}
	return strings.Join(append(sections, in.Prompt), "\n\n")
}

// Messages builds the first request of a turn.
func Messages(in Input) []chat.Message {
	var system []string
	for _, s := range []string{SystemPrompt(in.Mode, in.Native), in.Catalog, in.Environment, in.Instructions, language} {
		if s != "" {
			system = append(system, s)
		}
	}
	msgs := []chat.Message{{Role: chat.System, Content: strings.Join(system, "\n")}}
	msgs = append(msgs, TrimHistory(in.History)...)
	return append(msgs, chat.Message{Role: chat.User, Content: UserBody(in), Images: in.Images})
}

// Turns of earlier conversation sent with a prompt. Only the most recent ones
// keep their tool calls, which bounds the context they take.
const (
	maxHistoryTurns       = 4
	historyTurnsWithTools = 2
	toolResultPrefix      = "HACKL_TOOL_RESULT"
)

// IsTurnStart: a user message that is not a tool result starts a turn.
func IsTurnStart(m chat.Message) bool {
	return m.Role == chat.User && !strings.HasPrefix(m.Content, toolResultPrefix)
}

// TrimHistory keeps the last turns, the most recent ones with their calls.
func TrimHistory(history []chat.Message) []chat.Message {
	var turns [][]chat.Message
	for _, m := range history {
		if m.Role == chat.System || (strings.TrimSpace(m.Content) == "" && len(m.ToolCalls) == 0) {
			continue
		}
		if IsTurnStart(m) || len(turns) == 0 {
			turns = append(turns, []chat.Message{m})
		} else {
			turns[len(turns)-1] = append(turns[len(turns)-1], m)
		}
	}
	if len(turns) > maxHistoryTurns {
		turns = turns[len(turns)-maxHistoryTurns:]
	}
	var out []chat.Message
	for i, t := range turns {
		if i < len(turns)-historyTurnsWithTools && len(t) > 2 && t[len(t)-1].Role == chat.Assistant {
			t = []chat.Message{t[0], t[len(t)-1]}
		}
		out = append(out, t...)
	}
	return out
}

// DisplayHistory is the history as a chat view shows it: prompts and
// answers, no tool calls.
func DisplayHistory(history []chat.Message) []chat.Message {
	var out []chat.Message
	for i, m := range history {
		if m.Role == chat.Tool || (m.Role == chat.User && !IsTurnStart(m)) {
			continue
		}
		if m.Role == chat.Assistant && (len(m.ToolCalls) > 0 || (i+1 < len(history) && (history[i+1].Role == chat.Tool || (history[i+1].Role == chat.User && !IsTurnStart(history[i+1]))))) {
			continue
		}
		out = append(out, m)
	}
	return out
}
