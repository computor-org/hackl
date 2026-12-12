// Package cli is the hackl command: one-shot prompts, the REPL, review,
// models, serve and the editor protocols.
package cli

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Args are the parsed command line.
type Args struct {
	Command                      string // "", review, serve, models, acp, lsp
	EngineArg                    string
	ModelsRemove, ModelsInstall  string
	AllowRemote, Open, AllowYolo bool
	Host                         string
	Port                         int
	Runtime, Workflow, Sandbox   string
	Continue                     bool
	// Resume is "" for none, "-" to list the folder's sessions, else an id.
	Resume                  string
	Token                   string
	Prompt                  string
	Mode                    string
	Model, Endpoint, APIKey string
	MaxToolCalls            int
	Cwd                     string
	JSON, Yes, NoColor      bool
	Thinking, Staged, Codex bool
	Commit                  string
	MCPFilter               []string
	Help, Version           bool
}

// ArgError is a usage error.
type ArgError struct{ msg string }

func (e ArgError) Error() string { return e.msg }

func argErr(f string, a ...any) error { return ArgError{fmt.Sprintf(f, a...)} }

var (
	modes     = map[string]bool{"ask": true, "edit": true, "work": true, "agent": true, "yolo": true}
	valueFlag = map[string]bool{"--mode": true, "--model": true, "--endpoint": true, "--api-key": true, "--cwd": true, "--commit": true, "--mcp": true, "--max-tool-calls": true}
	sessionID = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-[0-9a-f]{6}$`)
)

// Parse reads argv without the program name.
func Parse(argv []string) (Args, error) {
	a := Args{Mode: "agent", Port: -1}
	var positional []string
	for i := 0; i < len(argv); i++ {
		tok := argv[i]
		if tok == "--" {
			positional = append(positional, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			positional = append(positional, tok)
			continue
		}
		flag, inline, hasInline := strings.Cut(tok, "=")
		value := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(argv) {
				return "", argErr("%s requires a value", flag)
			}
			i++
			return argv[i], nil
		}
		var v string
		var err error
		switch flag {
		case "-h", "--help":
			a.Help = true
		case "-v", "--version":
			a.Version = true
		case "--json":
			a.JSON = true
		case "-y", "--yes":
			a.Yes = true
		case "--no-color":
			a.NoColor = true
		case "--thinking":
			a.Thinking = true
		case "--staged":
			a.Staged = true
		case "--codex":
			a.Codex = true
		case "--allow-remote":
			a.AllowRemote = true
		case "--open":
			a.Open = true
		case "--no-open":
			a.Open = false
		case "--allow-yolo":
			a.AllowYolo = true
		case "--yolo":
			a.Mode = "yolo"
		case "-c", "--continue":
			a.Continue = true
		case "--resume":
			// An id has the shape 2026-12-11-a1b2c3; anything else is the prompt.
			switch {
			case hasInline:
				a.Resume = inline
			case i+1 < len(argv) && sessionID.MatchString(argv[i+1]):
				i++
				a.Resume = argv[i]
			default:
				a.Resume = "-"
			}
		case "--host", "--token", "--model", "--endpoint", "--api-key", "--cwd", "--commit", "--mcp":
			if v, err = value(); err != nil {
				return a, err
			}
			switch flag {
			case "--host":
				a.Host = v
			case "--token":
				a.Token = v
			case "--model":
				a.Model = v
			case "--endpoint":
				a.Endpoint = v
			case "--api-key":
				a.APIKey = v
			case "--cwd":
				a.Cwd = v
			case "--commit":
				a.Commit = v
			case "--mcp":
				a.MCPFilter = append(a.MCPFilter, v)
			}
		case "--port":
			if v, err = value(); err != nil {
				return a, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return a, argErr("--port requires a number from 0 to 65535")
			}
			a.Port = n
		case "--mode":
			if v, err = value(); err != nil {
				return a, err
			}
			if !modes[v] {
				return a, argErr("invalid --mode '%s' (ask|edit|work|agent|yolo)", v)
			}
			a.Mode = v
		case "--sandbox":
			if v, err = value(); err != nil {
				return a, err
			}
			if !map[string]bool{"off": true, "auto": true, "bwrap": true, "seatbelt": true, "wrapper": true}[v] {
				return a, argErr("--sandbox must be off, auto, bwrap, seatbelt or wrapper")
			}
			a.Sandbox = v
		case "--workflow":
			if v, err = value(); err != nil {
				return a, err
			}
			if v != "agentic" && v != "completion" {
				return a, argErr("--workflow must be agentic or completion")
			}
			a.Workflow = v
		case "--runtime":
			if v, err = value(); err != nil {
				return a, err
			}
			if v != "llama.cpp" && v != "omlx" {
				return a, argErr("--runtime must be llama.cpp or omlx")
			}
			a.Runtime = v
		case "--max-tool-calls":
			if v, err = value(); err != nil {
				return a, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return a, argErr("--max-tool-calls requires a positive integer, got '%s'", v)
			}
			a.MaxToolCalls = n
		default:
			if valueFlag[flag] {
				return a, argErr("%s requires a value", flag)
			}
			return a, argErr("unknown option: %s", flag)
		}
	}
	if len(positional) > 0 {
		switch positional[0] {
		case "review":
			a.Command = "review"
			positional = positional[1:]
		case "serve":
			a.Command = "serve"
			if len(positional) > 2 {
				return a, argErr("usage: hackl serve [model]")
			}
			if len(positional) == 2 {
				a.EngineArg = positional[1]
			}
			return a, nil
		case "acp", "lsp":
			a.Command = positional[0]
			if len(positional) > 1 {
				return a, argErr("usage: hackl %s", positional[0])
			}
			return a, nil
		case "models":
			a.Command = "models"
			rest := positional[1:]
			if len(rest) != 0 {
				if len(rest) != 2 || (rest[0] != "install" && rest[0] != "remove") {
					return a, argErr("usage: hackl models [install|remove <model>]")
				}
				if rest[0] == "install" {
					a.ModelsInstall = rest[1]
				} else {
					a.ModelsRemove = rest[1]
				}
			}
			positional = nil
		}
	}
	a.Prompt = strings.TrimSpace(strings.Join(positional, " "))
	if a.AllowRemote || a.Open || a.AllowYolo || a.Host != "" || a.Port >= 0 || a.Token != "" {
		return a, argErr("--open, --host, --port, --token, --allow-yolo, and --allow-remote require `hackl serve`")
	}
	return a, nil
}

// Help is the usage text.
const Help = `hackl - local-first AI coding agent

Usage:
  hackl [options] [prompt]        one-shot prompt (or pipe stdin)
  hackl [options]                 interactive REPL (in a terminal)
  hackl review [options] [note]   review staged/commit changes

Local engine (managed llama.cpp or oMLX, loopback-only):
  hackl serve [model]             foreground engine + Hackl WebUI, downloads nothing
  hackl models                    list recommended and installed models
  hackl models install <model>    download a managed model and its projector
  hackl models remove <model>     remove a managed model (--yes for scripts)
  serve options: --open, --no-open, --host, --port, --token, --allow-yolo
                 --endpoint <url> serves the WebUI against that server and starts no engine
                 --allow-remote binds the engine to 0.0.0.0 (DANGER)
  --runtime llama.cpp|omlx        engine for serve and models; omlx runs MLX models
                                  on Apple Silicon (brew install jundot/omlx/omlx)
  --workflow agentic|completion   model choice: agentic (default) or completion,
                                  a Coder model for autocomplete and code chat

Editors:
  hackl acp                       Agent Client Protocol over stdio (Zed, Neovim, VS Code)
  hackl lsp                       Language Server Protocol over stdio: inline completion

Options:
  --mode ask|edit|work|agent|yolo  tool permissions (default: agent)
  --yolo                       DANGER: no command policy, no approval prompts.
                               Runs any shell command. You are responsible for
                               whatever happens. Same as --mode yolo.
  --model <id>                 model id (default: endpoint's model)
  --endpoint <url>             OpenAI-compatible base URL (default: auto-detect)
  --api-key <key>              Bearer token for the endpoint (e.g. OpenRouter).
                               Prefer HACKL_API_KEY to keep it out of shell history.
  -c, --continue               continue this folder's latest session
  --resume [id]                resume a session; without an id, list this folder's sessions
  --sandbox auto|bwrap|seatbelt|wrapper|off
                               isolation for agent commands (default auto:
                               bubblewrap on Linux/WSL2, Seatbelt on macOS)
  --max-tool-calls <n>         tool-call budget per turn (default: 128)
  --cwd <dir>                  workspace root (default: current directory)
  --staged                     include staged git changes as context
  --commit <sha>               include a commit's diff as context
  --mcp <name>                 only connect the named MCP server (repeatable)
  --codex                      use the Codex backend
  --thinking                   show model reasoning
  --json                       emit NDJSON events (for scripting)
  -y, --yes                    auto-approve gated actions (non-interactive)
  --no-color                   disable ANSI colors
  -h, --help                   show this help
  -v, --version                show version

Context: mention files in the prompt with @path or @path:start-end.
Config:  ~/.config/hackl/config.json, ./.hackl/config.json, HACKL_* env, flags.
`
