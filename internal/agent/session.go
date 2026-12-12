package agent

import (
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
	MaxFileChars  int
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
	perm := prompt.PermissionsFor(in.Mode)
	home, _ := os.UserHomeDir()
	skills := prompt.DiscoverSkills(prompt.SkillDirs(s.Root, home))
	ws := tools.NewWorkspace(s.Root)
	ws.FS = s.FS
	cmds := &tools.Commands{Root: ws.Root, Sandbox: s.Settings.Sandbox, Host: sandbox.Local(), Yolo: perm.Yolo, Audit: s.Audit, Ask: s.Ask, Git: s.git}
	cp := checkpoint.New(ws.Root, in.Prompt)
	maxChars := s.Settings.MaxFileChars
	if maxChars <= 0 {
		maxChars = 24000
	}
	ask := func(ctx context.Context, r tools.ApprovalRequest) tools.Approval {
		if s.Ask == nil {
			return tools.Approval{}
		}
		return s.Ask(ctx, r)
	}

	var listing string
	if (in.Mode == prompt.Work || in.Mode == prompt.Agent || in.Mode == prompt.Yolo) && IsOrientationPrompt(in.Prompt) {
		emit(Event{Type: EvPhase, Text: "Inspecting workspace files..."})
		if r := ws.SearchFiles(ctx, tools.SearchFilesRequest{Glob: "**/*", MaxResults: 50}); r.OK {
			listing = r.Content
		}
	}

	run := func(ctx context.Context, c tools.Call) tools.Result {
		if bad, ok := c.Args["_invalid"].(string); ok {
			return tools.Fail("The arguments of %s are not valid JSON: %.200s", c.Name, bad)
		}
		if unknown, ok := c.Args["_unknown"].(string); ok {
			return tools.Fail("Unknown tool: %s.", unknown)
		}
		switch c.Name {
		case tools.ReadFile:
			r, err := tools.DecodeReadFile(c.Args)
			if err != nil {
				return tools.Fail("%s", err)
			}
			res := ws.ReadFile(ctx, r, maxChars)
			if len(res.Images) > 0 && s.Settings.Vision != nil && !*s.Settings.Vision {
				return tools.Fail("This model cannot see images. Load a multimodal model (with its projector) to read them.")
			}
			return res
		case tools.SearchFiles:
			r, err := tools.DecodeSearchFiles(c.Args)
			if err != nil {
				return tools.Fail("%s", err)
			}
			if listing != "" && r.Query == "" {
				lines := strings.Split(listing, "\n")
				if r.MaxResults > 0 && r.MaxResults < len(lines) {
					lines = lines[:r.MaxResults]
				}
				return tools.Result{OK: true, Content: strings.Join(lines, "\n")}
			}
			return ws.SearchFiles(ctx, r)
		case tools.ReadSkill:
			r, err := tools.DecodeReadSkill(c.Args)
			if err != nil {
				return tools.Fail("%s", err)
			}
			text, err := prompt.ReadSkill(skills, r.Skill, r.File)
			if err != nil {
				return tools.Fail("%s", err)
			}
			return tools.Result{OK: true, Content: text}
		case tools.ReplaceText, tools.CreateFile:
			if !perm.Edits {
				return tools.Fail("%s is only available in Edit, Work, Agent and Yolo mode.", c.Name)
			}
			if res := s.git.Check(ctx, ws.Root, ask); !res.OK {
				return res
			}
			cp.BeforeChange()
			if c.Name == tools.ReplaceText {
				r, err := tools.DecodeReplaceText(c.Args)
				if err != nil {
					return tools.Fail("%s", err)
				}
				return ws.ReplaceText(ctx, r)
			}
			r, err := tools.DecodeCreateFile(c.Args)
			if err != nil {
				return tools.Fail("%s", err)
			}
			return ws.CreateFile(ctx, r)
		case tools.RunCommand:
			if !perm.Commands {
				return tools.Fail("run_command is only available in Agent and Yolo mode.")
			}
			r, err := tools.DecodeRunCommand(c.Args)
			if err != nil {
				return tools.Fail("%s", err)
			}
			cp.BeforeChange()
			return cmds.Run(ctx, r)
		}
		if s.MCP.Has(c.Name) {
			return s.callMCP(ctx, c, ask)
		}
		return tools.Fail("Unknown tool: %s.", c.Name)
	}

	native := s.Settings.Native
	var catalog []string
	if sc := prompt.SkillCatalog(skills, native); sc != "" {
		catalog = append(catalog, sc)
	}
	if !native {
		if mc := s.MCP.Catalog(); mc != "" {
			catalog = append(catalog, mc)
		}
	}
	images := in.Images
	if s.Settings.Vision != nil && !*s.Settings.Vision {
		images = nil
	}
	env := prompt.Environment(in.Mode, ws.Root, s.Settings.Sandbox, time.Now())
	pin := prompt.Input{Prompt: in.Prompt, Context: s.context(in.Context, ws.Root, listing, home), Mode: in.Mode, Native: native,
		History: in.History, Targets: in.Targets, CreateAnnotations: in.CreateAnnotations,
		Catalog: strings.Join(catalog, "\n"), Environment: env, Images: images}
	msgs := prompt.Messages(pin)
	textIn := pin
	textIn.Native = false
	textCatalog := []string{prompt.SkillCatalog(skills, false), s.MCP.Catalog()}
	textIn.Catalog = strings.TrimSpace(strings.Join(textCatalog, "\n"))
	textSystem := prompt.Messages(textIn)[0].Content

	tokens := EstimateTokens(msgs)
	emit(Event{Type: EvTokenBudget, InputTokens: tokens, MaxContextTokens: s.Settings.ContextTokens})
	emit(Event{Type: EvPhase, Text: fmt.Sprintf("Prompt ready · ~%d / %d tokens", tokens, s.Settings.ContextTokens)})

	specs := tools.Specs(perm.Edits, perm.Commands, perm.Yolo, len(skills) > 0)
	specs = append(specs, s.MCP.Specs()...)
	known := func(name string) bool {
		switch name {
		case tools.ReadFile, tools.SearchFiles:
			return true
		case tools.ReplaceText, tools.CreateFile:
			return perm.Edits
		case tools.RunCommand:
			return perm.Commands
		case tools.ReadSkill:
			return len(skills) > 0
		}
		return s.MCP.Has(name)
	}
	maxCalls := in.MaxToolCalls
	if maxCalls <= 0 {
		maxCalls = DefaultMaxToolCalls
	}
	loop := &Loop{Backend: s.Backend, Native: native, Specs: specs, Known: known, Run: run, MaxToolCalls: maxCalls,
		ContextTokens: s.Settings.ContextTokens, Emit: emit, TextSystem: textSystem,
		NativeFailed: func(error) { s.Settings.Native = false }}
	a, err := loop.Turn(ctx, msgs)
	if err != nil {
		if ctx.Err() == nil {
			emit(Event{Type: EvError, Message: err.Error()})
		}
		return a, err
	}
	emit(Event{Type: EvDone, Content: a.Content, Reasoning: a.Reasoning})
	return a, nil
}

func (s *Session) context(editor, root, listing, home string) string {
	if editor == "" {
		editor = "[no editor context]"
	}
	sections := []string{"workspace root: " + root, editor}
	for _, f := range prompt.ReadInstructions(root, home) {
		sections = append(sections, f.Label+", follow them unless the user says otherwise:\n"+f.Text)
	}
	if listing != "" {
		sections = append(sections, "workspace files (collected by Hackl):\n"+listing+"\nUse this inventory for orientation; do not repeat an empty search unless more detail is needed.")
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
