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
	Command                      string // "", review, serve, models, acp, lsp, doctor, update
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
	Effort                  string
	MCPFilter               []string
	Help, Version           bool
}

// ArgError is a usage error.
type ArgError struct{ msg string }

func (e ArgError) Error() string { return e.msg }

func argErr(f string, a ...any) error { return ArgError{fmt.Sprintf(f, a...)} }

var (
	modes     = map[string]bool{"ask": true, "edit": true, "work": true, "agent": true, "yolo": true}
	sessionID = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-[0-9a-f]{6}$`)
)

var (
	boolFlags = map[string]func(*Args){
		"-h": func(a *Args) { a.Help = true }, "--help": func(a *Args) { a.Help = true },
		"-v": func(a *Args) { a.Version = true }, "--version": func(a *Args) { a.Version = true },
		"--json": func(a *Args) { a.JSON = true }, "-y": func(a *Args) { a.Yes = true }, "--yes": func(a *Args) { a.Yes = true },
		"--no-color": func(a *Args) { a.NoColor = true }, "--thinking": func(a *Args) { a.Thinking = true },
		"--staged": func(a *Args) { a.Staged = true }, "--codex": func(a *Args) { a.Codex = true },
		"--allow-remote": func(a *Args) { a.AllowRemote = true }, "--open": func(a *Args) { a.Open = true },
		"--no-open": func(a *Args) { a.Open = false }, "--allow-yolo": func(a *Args) { a.AllowYolo = true },
		"--yolo": func(a *Args) { a.Mode = "yolo" }, "-c": func(a *Args) { a.Continue = true }, "--continue": func(a *Args) { a.Continue = true },
	}
	stringFlags = map[string]func(*Args, string) error{
		"--host": func(a *Args, v string) error { a.Host = v; return nil }, "--token": func(a *Args, v string) error { a.Token = v; return nil },
		"--model": func(a *Args, v string) error { a.Model = v; return nil }, "--effort": func(a *Args, v string) error { a.Effort = v; return nil }, "--endpoint": func(a *Args, v string) error { a.Endpoint = v; return nil },
		"--api-key": func(a *Args, v string) error { a.APIKey = v; return nil }, "--cwd": func(a *Args, v string) error { a.Cwd = v; return nil },
		"--commit": func(a *Args, v string) error { a.Commit = v; return nil },
		"--mcp":    func(a *Args, v string) error { a.MCPFilter = append(a.MCPFilter, v); return nil },
		"--port": func(a *Args, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 65535 {
				return argErr("--port requires a number from 0 to 65535")
			}
			a.Port = n
			return nil
		},
		"--mode": func(a *Args, v string) error {
			if !modes[v] {
				return argErr("invalid --mode '%s' (ask|edit|work|agent|yolo)", v)
			}
			a.Mode = v
			return nil
		},
		"--sandbox": func(a *Args, v string) error {
			if !map[string]bool{"off": true, "auto": true, "bwrap": true, "seatbelt": true, "wrapper": true}[v] {
				return argErr("--sandbox must be off, auto, bwrap, seatbelt or wrapper")
			}
			a.Sandbox = v
			return nil
		},
		"--workflow": func(a *Args, v string) error {
			if v != "agentic" && v != "completion" {
				return argErr("--workflow must be agentic or completion")
			}
			a.Workflow = v
			return nil
		},
		"--runtime": func(a *Args, v string) error {
			if v != "llama.cpp" && v != "omlx" && v != "splash" {
				return argErr("--runtime must be llama.cpp, omlx or splash")
			}
			a.Runtime = v
			return nil
		},
		"--max-tool-calls": func(a *Args, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				return argErr("--max-tool-calls requires a positive integer, got '%s'", v)
			}
			a.MaxToolCalls = n
			return nil
		},
	}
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
		if set, ok := boolFlags[flag]; ok {
			set(&a)
			continue
		}
		if flag == "--resume" {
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
			continue
		}
		set, ok := stringFlags[flag]
		if !ok {
			return a, argErr("unknown option: %s", flag)
		}
		if !hasInline {
			if i+1 >= len(argv) {
				return a, argErr("%s requires a value", flag)
			}
			i++
			inline = argv[i]
		}
		if err := set(&a, inline); err != nil {
			return a, err
		}
	}
	return command(a, positional)
}

// command reads the subcommand and the prompt from the positional words.
func command(a Args, positional []string) (Args, error) {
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
		case "acp", "lsp", "doctor", "update":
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

Local engine (managed llama.cpp, Splash or oMLX, loopback-only):
  hackl serve [model]             foreground engine + Hackl WebUI, downloads nothing
  hackl models                    list recommended and installed models
  hackl doctor                    machine, runtime, recommended model and running server
  hackl models install <model>    download a managed model and its projector
  hackl models remove <model>     remove a managed model (--yes for scripts)
  serve options: --open, --no-open, --host, --port, --token, --allow-yolo
                 --endpoint <url> serves the WebUI against that server and starts no engine
                 --allow-remote binds the engine to 0.0.0.0 (DANGER)
  --runtime llama.cpp|omlx|splash engine for serve and models (default: Splash on
                                  Apple Silicon with macOS 26.4+ for Qwen4,
                                  llama.cpp otherwise); omlx runs MLX models
                                  on Apple Silicon (brew install jundot/omlx/omlx)
  --workflow agentic|completion   model choice: agentic (default) or completion,
                                  a Coder model for autocomplete and code chat

Editors:
  hackl acp                       Agent Client Protocol over stdio (Zed, Neovim, VS Code)
  hackl lsp                       Language Server Protocol over stdio: inline completion

Updates:
  hackl update                    install the newest release now. A hackl installed
                                  by the install script also checks once a day in
                                  the background; HACKL_DISABLE_AUTOUPDATE=1 stops it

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
  --effort <level>             reasoning effort: off, low, medium, high, xhigh
                               (default: medium, or the model's own where it
                               has no medium, such as high for Qwen4)
  --json                       emit NDJSON events (for scripting)
  -y, --yes                    auto-approve gated actions (non-interactive)
  --no-color                   disable ANSI colors
  -h, --help                   show this help
  -v, --version                show version

Context: mention files in the prompt with @path or @path:start-end.
Config:  ~/.config/hackl/config.json, ./.hackl/config.json, HACKL_* env, flags.
`
