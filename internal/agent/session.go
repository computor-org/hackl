package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/computor-org/hackl/internal/chat"
	"github.com/computor-org/hackl/internal/checkpoint"
	"github.com/computor-org/hackl/internal/config"
	"github.com/computor-org/hackl/internal/mcp"
	"github.com/computor-org/hackl/internal/policy"
	"github.com/computor-org/hackl/internal/prompt"
	"github.com/computor-org/hackl/internal/sandbox"
	"github.com/computor-org/hackl/internal/tools"
)

// DefaultMaxToolCalls bounds the tool calls of one turn unless configured.
const DefaultMaxToolCalls = 128

// Settings are a session's fixed parameters.
type Settings struct {
	MaxFileChars int
	// MaxToolCalls bounds a turn that names no bound itself.
	MaxToolCalls  int
	ContextTokens int
	Sandbox       sandbox.Config
	// Remote is set when prompts leave this machine (Codex, a hosted API);
	// private workspaces are then refused.
	Remote       bool
	PrivatePaths []string
	// Vision is false when the model cannot take images, nil when unknown.
	Vision *bool
	// Native uses the server's tool calling; false uses the text protocol.
	Native bool
}

// Session runs turns in one workspace against one backend.
type Session struct {
	Backend  chat.Backend
	Root     string
	Settings Settings
	MCP      *mcp.Manager
	Ask      tools.Approver
	Audit    func(string)
	// FS routes file text through an editor, when one is attached.
	FS  tools.FileSystem
	git *tools.GitGate
}

// TurnInput is one user prompt.
type TurnInput struct {
	Prompt            string
	Context           string
	Mode              prompt.Mode
	Targets           []prompt.Target
	History           []chat.Message
	CreateAnnotations bool
	Images            []string
	MaxToolCalls      int
}

var orientationPrompt = []*regexp.Regexp{
	regexp.MustCompile(`\b(?:list|show|enumerate)\b.*\bfiles?\b`),
	regexp.MustCompile(`\bwhat\s+is\s+this\s+(?:place|directory|folder|workspace|project|repo|repository)\b`),
	regexp.MustCompile(`\bwhat\s+is\s+in\s+(?:this|the)\s+(?:directory|folder|workspace|project|repo|repository)\b`),
	regexp.MustCompile(`\bwhere\s+am\s+i\b`),
	regexp.MustCompile(`\b(?:current|working)\s+(?:directory|folder|workspace|project|repo|repository)\b`),
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// IsOrientationPrompt recognizes questions about the workspace itself, which
// get a file listing up front.
func IsOrientationPrompt(p string) bool {
	n := strings.TrimSpace(nonWord.ReplaceAllString(strings.ToLower(p), " "))
	for _, re := range orientationPrompt {
		if re.MatchString(n) {
			return true
		}
	}
	return false
}

// Turn runs one prompt to its answer.
func (s *Session) Turn(ctx context.Context, in TurnInput, emit func(Event)) (Answer, error) {
	if emit == nil {
		emit = func(Event) {}
	}
	if s.Settings.Remote {
		if p := config.PrivatePathFor(s.Root, s.Settings.PrivatePaths); p != "" {
			msg := config.PrivateWorkspaceRefusal(s.Root, p)
			emit(Event{Type: EvError, Message: msg})
			return Answer{Content: msg}, nil
		}
	}
	if s.git == nil {
		s.git = tools.NewGitGate()
	}
	t := s.newTurn(ctx, in, emit)
	msgs, textSystem := s.messages(in, t)
	tokens := EstimateTokens(msgs)
	emit(Event{Type: EvTokenBudget, InputTokens: tokens, MaxContextTokens: s.Settings.ContextTokens})
	emit(Event{Type: EvPhase, Text: fmt.Sprintf("Prompt ready · ~%d / %d tokens", tokens, s.Settings.ContextTokens)})
	maxCalls := cmp.Or(max(in.MaxToolCalls, 0), max(s.Settings.MaxToolCalls, 0), DefaultMaxToolCalls)
	specs := append(tools.Specs(t.perm.Edits, t.perm.Commands, t.perm.Yolo, len(t.skills) > 0), s.MCP.Specs()...)
	loop := &Loop{Backend: s.Backend, Native: s.Settings.Native, Specs: specs, Known: t.known, Run: t.run, MaxToolCalls: maxCalls,
		ContextTokens: s.Settings.ContextTokens, Emit: emit, TextSystem: textSystem,
		NativeFailed: func(error) { s.Settings.Native = false }}
	a, err := loop.Turn(ctx, msgs)
	if err != nil {
		if ctx.Err() == nil {
			emit(Event{Type: EvError, Message: err.Error()})
		}
		return a, err
	}
	if in.CreateAnnotations {
		ann := prompt.ParseAnnotations(a.Content, in.Targets)
		a.Annotations = &ann
	}
	emit(Event{Type: EvDone, Content: a.Content, Reasoning: a.Reasoning, Annotations: a.Annotations})
	return a, nil
}

// turn holds what one turn's tools work with.
type turn struct {
	s        *Session
	perm     prompt.Permissions
	skills   []prompt.Skill
	ws       *tools.Workspace
	cmds     *tools.Commands
	cp       *checkpoint.Store
	maxChars int
	// listing answers an empty search, collected up front for questions about
	// the workspace itself.
	listing string
	home    string
}

func (s *Session) newTurn(ctx context.Context, in TurnInput, emit func(Event)) *turn {
	home, _ := os.UserHomeDir()
	t := &turn{s: s, perm: prompt.PermissionsFor(in.Mode), home: home, maxChars: s.Settings.MaxFileChars}
	t.skills = prompt.DiscoverSkills(prompt.SkillDirs(s.Root, home))
	t.ws = tools.NewWorkspace(s.Root)
	t.ws.FS = s.FS
	t.cmds = &tools.Commands{Root: t.ws.Root, Sandbox: s.Settings.Sandbox, Host: sandbox.Local(), Yolo: t.perm.Yolo, Audit: s.Audit, Ask: s.Ask, Git: s.git}
	t.cp = checkpoint.New(t.ws.Root, in.Prompt)
	if t.maxChars <= 0 {
		t.maxChars = 24000
	}
	// With a shell the model lists the workspace itself, as it would anyway.
	if in.Mode == prompt.Work && IsOrientationPrompt(in.Prompt) {
		emit(Event{Type: EvPhase, Text: "Inspecting workspace files..."})
		if r := t.ws.SearchFiles(ctx, tools.SearchFilesRequest{Glob: "**/*", MaxResults: 50}); r.OK {
			t.listing = r.Content
		}
	}
	return t
}

func (t *turn) ask(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
	if t.s.Ask == nil {
		return tools.Approval{}
	}
	return t.s.Ask(ctx, r)
}

func (t *turn) known(name string) bool {
	switch name {
	case tools.ReadFile, tools.SearchFiles:
		return true
	case tools.ReplaceText, tools.CreateFile:
		return t.perm.Edits
	case tools.RunCommand:
		return t.perm.Commands
	case tools.ReadSkill:
		return len(t.skills) > 0
	}
	return t.s.MCP.Has(name)
}

// run dispatches one call to its tool.
func (t *turn) run(ctx context.Context, c tools.Call) tools.Result {
	if bad, ok := c.Args["_invalid"].(string); ok {
		return tools.Fail("The arguments of %s are not valid JSON: %.200s", c.Name, bad)
	}
	if unknown, ok := c.Args["_unknown"].(string); ok {
		return tools.Fail("Unknown tool: %s.", unknown)
	}
	switch c.Name {
	case tools.ReadFile:
		return t.readFile(ctx, c)
	case tools.SearchFiles:
		return t.search(ctx, c)
	case tools.ReadSkill:
		r, err := tools.DecodeReadSkill(c.Args)
		if err != nil {
			return tools.Fail("%s", err)
		}
		text, err := prompt.ReadSkill(t.skills, r.Skill, r.File)
		if err != nil {
			return tools.Fail("%s", err)
		}
		return tools.Result{OK: true, Content: text}
	case tools.ReplaceText, tools.CreateFile:
		return t.edit(ctx, c)
	case tools.RunCommand:
		if !t.perm.Commands {
			return tools.Fail("bash is only available in Agent and Yolo mode.")
		}
		r, err := tools.DecodeRunCommand(c.Args)
		if err != nil {
			return tools.Fail("%s", err)
		}
		t.cp.BeforeChange()
		return t.cmds.Run(ctx, r)
	}
	if t.s.MCP.Has(c.Name) {
		return t.s.callMCP(ctx, c, t.ask)
	}
	return tools.Fail("Unknown tool: %s.", c.Name)
}

func (t *turn) readFile(ctx context.Context, c tools.Call) tools.Result {
	r, err := tools.DecodeReadFile(c.Args)
	if err != nil {
		return tools.Fail("%s", err)
	}
	res := t.ws.ReadFile(ctx, r, t.maxChars)
	if len(res.Images) > 0 && t.s.Settings.Vision != nil && !*t.s.Settings.Vision {
		return tools.Fail("This model cannot see images. Load a multimodal model (with its projector) to read them.")
	}
	return res
}

func (t *turn) search(ctx context.Context, c tools.Call) tools.Result {
	r, err := tools.DecodeSearchFiles(c.Args)
	if err != nil {
		return tools.Fail("%s", err)
	}
	if t.listing != "" && r.Query == "" {
		lines := strings.Split(t.listing, "\n")
		if r.MaxResults > 0 && r.MaxResults < len(lines) {
			lines = lines[:r.MaxResults]
		}
		return tools.Result{OK: true, Content: strings.Join(lines, "\n")}
	}
	return t.ws.SearchFiles(ctx, r)
}

func (t *turn) edit(ctx context.Context, c tools.Call) tools.Result {
	if !t.perm.Edits {
		return tools.Fail("%s is only available in Edit, Work, Agent and Yolo mode.", c.Name)
	}
	if res := t.s.git.Check(ctx, t.ws.Root, t.ask); !res.OK {
		return res
	}
	t.cp.BeforeChange()
	if c.Name == tools.ReplaceText {
		r, err := tools.DecodeReplaceText(c.Args)
		if err != nil {
			return tools.Fail("%s", err)
		}
		return t.ws.ReplaceText(ctx, r)
	}
	r, err := tools.DecodeCreateFile(c.Args)
	if err != nil {
		return tools.Fail("%s", err)
	}
	return t.ws.CreateFile(ctx, r)
}

// messages builds the first request, and the system prompt for the text
// protocol in case the server refuses tool schemas.
func (s *Session) messages(in TurnInput, t *turn) ([]chat.Message, string) {
	native := s.Settings.Native
	images := in.Images
	if s.Settings.Vision != nil && !*s.Settings.Vision {
		images = nil
	}
	pin := prompt.Input{Prompt: in.Prompt, Context: s.context(in.Context, t.listing), Mode: in.Mode, Native: native,
		History: in.History, Targets: in.Targets, CreateAnnotations: in.CreateAnnotations,
		Environment: prompt.Environment(in.Mode, t.ws.Root, s.Settings.Sandbox, time.Now()), Images: images,
		Instructions: instructions(t.ws.Root, t.home)}
	catalog := func(native bool) string {
		parts := []string{prompt.SkillCatalog(t.skills, native)}
		if !native {
			parts = append(parts, s.MCP.Catalog())
		}
		return strings.TrimSpace(strings.Join(parts, "\n"))
	}
	pin.Catalog = catalog(native)
	textIn := pin
	textIn.Native, textIn.Catalog = false, catalog(false)
	return prompt.Messages(pin), prompt.Messages(textIn)[0].Content
}

// instructions joins the instruction files for the system message.
func instructions(root, home string) string {
	var parts []string
	for _, f := range prompt.ReadInstructions(root, home) {
		parts = append(parts, f.Label+", follow them unless the user says otherwise:\n"+f.Text)
	}
	return strings.Join(parts, "\n\n")
}

func (s *Session) context(editor, listing string) string {
	if editor == "" {
		editor = "[no editor context]"
	}
	// The environment block names the workspace root.
	sections := []string{editor}
	if listing != "" {
		names := strings.ReplaceAll(listing, ": file name match", "")
		sections = append(sections, "workspace files (collected by Hackl):\n"+names+"\nUse this inventory for orientation; do not repeat an empty search unless more detail is needed.")
	}
	return strings.Join(sections, "\n\n")
}

// callMCP: MCP tools are untrusted by default. Every call goes through the
// approval gate, and like a command prefix a tool can be allowed for the
// session or always ("mcp:server__tool" in commands.allow).
func (s *Session) callMCP(ctx context.Context, c tools.Call, ask func(context.Context, tools.ApprovalRequest) tools.Approval) tools.Result {
	prefix := "mcp:" + strings.TrimPrefix(c.Name, "mcp__")
	if !policy.AllowedPrefixes()[prefix] {
		args, _ := json.Marshal(c.Args)
		detail := string(args)
		if len(detail) > 500 {
			detail = detail[:500] + "..."
		}
		a := ask(ctx, tools.ApprovalRequest{Title: "Run MCP tool?", Detail: c.Name + "\n\n" + detail, ApproveLabel: "Run", DenyLabel: "Deny",
			Prefix: prefix, Scopes: []policy.Scope{policy.Once, policy.Session, policy.Always}})
		if !a.Approved {
			return tools.Fail("MCP tool call denied by user.")
		}
		if a.Scope == policy.Session || a.Scope == policy.Always {
			policy.AllowForSession(prefix)
		}
		if a.Scope == policy.Always {
			policy.PersistAllowedCommand(prefix)
		}
	}
	return s.MCP.Call(ctx, c.Name, c.Args)
}
