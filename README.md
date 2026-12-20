<p align="center">
  <img src="packages/vscode/media/hackl-logo.png" alt="Hackl" width="200">
</p>

<h1 align="center">Hackl</h1>

<p align="center">Hack with local AI.</p>

Hackl is a local-first AI coding assistant. It talks to a local OpenAI-compatible
server by default, with no forced sign-in and no telemetry. It finds these
servers on their default ports:

| Server | Port | Chat and agent | Autocomplete (FIM) |
| --- | --- | --- | --- |
| llama.cpp | 8080, 8081 | yes | `/infill` |
| LM Studio (GGUF and MLX) | 1234 | yes | `/v1/completions` |
| oMLX (MLX) | 8000 | yes | `/v1/completions` |
| Strata | 8095 | yes | no, use a separate FIM server |
| Ollama | 11434 | yes | untested |

Hackl is one program, `hackl`, built from Go's standard library alone. The
terminal CLI, the web UI, the VS Code extension and other editors all run the
same agent, and all of them can use Model Context Protocol (MCP) tools.

## Purpose

Hackl is built for Computor, a platform for stepwise programming education. The
graded capability modes exist so a course can hand students an assistant that
reads and explains before it edits, and edits before it runs commands. A student
learns each step under a tool budget instead of getting a finished solution.

That focus does not limit the tool. Hackl is also a general-purpose local AI
coding harness: the same shared core drives the CLI, the VS Code extension, and
MCP tools for everyday work outside any course.

## Install

- **VS Code:** install
  [computor-org.hackl](https://marketplace.visualstudio.com/items?itemName=computor-org.hackl).
  The extension carries the `hackl` program for your platform.
- **CLI, web UI, other editors:** on Linux and macOS run

  ```sh
  curl -fsSL https://raw.githubusercontent.com/computor-org/hackl/main/scripts/install.sh | sh
  ```

  and on Windows, in PowerShell,

  ```powershell
  irm https://raw.githubusercontent.com/computor-org/hackl/main/scripts/install.ps1 | iex
  ```

  The script puts the newest stable `hackl` in `~/.local/bin`
  (`%LOCALAPPDATA%\Programs\hackl` on Windows) after checking it against the
  release's `SHA256SUMS`. It needs nothing else installed.

  That copy keeps itself current. Once a day it asks GitHub for the newest
  release, in the background, and the new version takes over at the next
  start. A pre-release install also follows pre-releases. `hackl update`
  updates at once, and `HACKL_DISABLE_AUTOUPDATE=1` turns the daily check off.
  A `hackl` installed any other way, such as a binary from
  [GitHub Releases](https://github.com/computor-org/hackl/releases) placed
  elsewhere, is never replaced. The VS Code extension uses its own copy and
  needs no CLI.

Leave the endpoint empty to use Hackl's managed local engine. See the
[llama.cpp setup](docs/setup-llamacpp.md) or connect
[LM Studio](docs/setup-lmstudio.md), [Ollama](docs/setup-ollama.md), or
[OpenRouter](docs/setup-openrouter.md).

## Responsibility

You are responsible for how you use Hackl and for what its agent does to your
files and system. Read the diff before you keep it, work on a clean branch or in
a sandbox, and keep backups. Local models are fallible and will sometimes
propose wrong or destructive changes.

Modes set how much the agent may do without asking:

| Mode | Capability |
| --- | --- |
| Ask | read only |
| Edit | read and exact edits |
| Work | read, edit, and search |
| Agent | the above plus commands: read-only and sandboxed build and test commands run directly, the rest asks |
| Yolo | the above with no command policy and no approval: runs any shell command |

Yolo mode (`--yolo` or `--mode yolo` in the CLI, the Yolo entry in the VS Code
mode menu) removes the safeguards on purpose. It runs whatever command the model
emits, including pipes and redirects, with no confirmation. Use it only when you
accept that risk and the workspace is disposable.

### Sandbox

Agent and Yolo commands run in a sandbox by default (`auto`):

| Platform | Mechanism | Commands may |
| --- | --- | --- |
| Linux, WSL2 | bubblewrap (`bwrap`) | read everything, write only the workspace and temp directories |
| macOS | Seatbelt (`sandbox-exec`) | read everything, write only the workspace and temp directories |
| Windows | `wrapper` when configured, otherwise none | depends on the wrapper |

On Linux and inside WSL2 install bubblewrap first (`apt install bubblewrap`);
`hackl models` points it out when it is missing. Hackl itself runs inside WSL2
like on Linux, and its managed llama.cpp uses the CUDA build there and on any
NVIDIA machine whose driver supports CUDA 12.8 or later.

Inside the workspace, `.git/hooks`, `.git/config`, `.hackl` and `.vscode` stay
read-only, because hooks and editor settings run later outside the sandbox.
Credentials are hidden: `~/.ssh`, `~/.gnupg`, `~/.aws`, `~/.azure`, `~/.kube`,
`~/.docker`, `~/.netrc`, `~/.git-credentials`, `~/.npmrc`, `~/.pypirc`,
`~/.config/gh`, `~/.config/gcloud` and `~/.config/hackl`. When a command fails
with a permission error inside the sandbox, as `git push` over SSH does, Hackl
asks once whether to run it again without the sandbox. `--yes` never approves
that.

The network stays reachable unless `network` is `false`. `wrapper` runs every
command through a configured prefix instead, for example WSL2 from Windows or an
Incus container:

```json
{
  "sandbox": { "mode": "wrapper", "wrapper": ["wsl.exe", "--cd", "{cwd}", "-e"] },
  "privatePaths": ["~/Nextcloud", "~/Dropbox"],
  "commands": { "allow": ["git push", "cargo publish"] }
}
```

These settings live in `~/.config/hackl/config.json` (CLI, web UI, editors) or in
the VS Code user settings `hackl.sandbox.*` and `hackl.privatePaths`. A
repository's own `.hackl/config.json` or `.vscode/settings.json` cannot change
them. `--sandbox off|auto|bwrap|seatbelt|wrapper` overrides the mode for one CLI
run.

### Command approvals

In Agent mode with the sandbox active, every command runs without asking,
including here-documents, variables and command substitution. The sandbox keeps
writes in the workspace and temp folders and can block the network, and
`/undo` restores the files a turn changed. Git commands other than read-only
ones (`git status`, `git diff`, `git log`, ...) still ask, because undo does not
restore history.

Without a sandbox, read-only commands (`ls`, `rg`, `git status`, ...) run
without asking and other commands ask. The answer can cover the command prefix
(`git push`, `python`) once, for the session, or always. "Always" adds the
prefix to `commands.allow` in the user config. Risky commands (`rm`, `sudo`,
`curl`, `git reset --hard`, package installs, paths outside the workspace) ask
with a warning. Plain commands may be chained with `&&`, `||`, `;`, `|` and
redirections, such as `cd build && make -j4`: each command in the line is
judged on its own and the strictest result applies. Command substitution,
variables, here-documents and background jobs need the sandbox or Yolo mode.

### Undo

Before an agent turn first changes the workspace, Hackl records its files in a
separate Git directory under `~/.local/state/hackl` (or the runtime directory).
`/undo` in the CLI, the VS Code chat or the web UI restores the files the last
turn changed and removes the files it created. Your own repository, index and
history are never touched, files your `.gitignore` excludes are not recorded,
and edits you made after that turn are rolled back with it.

### Images and PDFs

With a multimodal model (Qwen4 with its projector) Hackl sends images to the
model: `@shot.png` in a CLI prompt, pasted or dropped into the VS Code chat or
attached in the web UI, and image files the agent opens with `read_file`.
Hackl asks the server whether the model takes images and tells a text-only
model that it cannot. `read_file` on a PDF returns its text through poppler's
`pdftotext`, twenty pages at a time, when that is installed; otherwise the
model uses a PDF tool from an MCP server.

### Instructions, skills and MCP servers

Hackl follows your own instruction file in every project: the first of
`~/.config/hackl/AGENTS.md`, `~/.codex/AGENTS.md` and `~/.claude/CLAUDE.md`.
Then come the project's `AGENTS.md` (or `CLAUDE.md`) files from the repository
root down to the workspace folder.

Skills are folders with a `SKILL.md` whose front matter has a `name` and a
`description`, in `~/.config/hackl/skills`, `~/.agents/skills` or the project's
`.agents/skills`. The model sees their names and descriptions and loads a skill
when a task matches it.

MCP servers in the `mcp` block of `~/.config/hackl/config.json` serve the CLI,
the web UI and the editors, and in VS Code `hackl.mcp` adds to them:

```json
{ "mcp": { "search": { "type": "local", "command": ["my-mcp-server", "--stdio"] } } }
```

Each MCP tool call asks first, and the answer can cover the tool once, for the
session or always.

### Private folders

A workspace under one of the `privatePaths` works only with a local model. With
Codex or a hosted endpoint Hackl refuses the turn before anything is sent.

## Tool calls

With servers that support native tool calls (llama.cpp with `--jinja`, oMLX,
LM Studio, hosted APIs), the model calls tools natively and may call several
at once, and reads and searches of one answer run in parallel. Other servers get
Hackl's text protocol (`HACKL_TOOL {...}`), and Hackl switches to it by itself
when a server refuses tool definitions. `"toolCalls": "text"` in the config
or `HACKL_TOOL_CALLS=text` forces the text protocol.

## Answers in the terminal

In a terminal the CLI draws answers with styles and colors: headings, bold,
lists, quotes and links, tables fitted to the window, highlighted code blocks,
and LaTeX as Unicode, with fractions, sums and matrices laid out over several
lines. Piped output, `--json`, `--no-color`, `NO_COLOR` and `TERM=dumb` keep the
raw Markdown, and `FORCE_HYPERLINK=0` turns off clickable links.

## Web UI

`hackl serve` runs the agent behind a loopback WebSocket and serves the web
UI, with Markdown and LaTeX rendering, highlighted code with a copy button and
image attachments:

```bash
hackl serve --open
```

It binds `127.0.0.1` only and prints a one-time URL carrying an auth token, and the
server immediately swaps the token into an `HttpOnly` cookie and redirects, so it
never lingers in the address bar. All five modes are available (default agent), and
yolo requires `--allow-yolo`. See [`SECURITY.md`](SECURITY.md).

## Editors

`hackl acp` speaks the [Agent Client Protocol](https://agentclientprotocol.com)
on stdin and stdout, and `hackl lsp` serves inline completion over the Language
Server Protocol. The VS Code extension uses both. In Zed, add Hackl as an agent
server:

```json
{ "agent_servers": { "Hackl": { "command": "hackl", "args": ["acp"] } } }
```

In Neovim 0.12, `hackl lsp` gives inline completion:

```lua
vim.lsp.config("hackl", { cmd = { "hackl", "lsp" }, filetypes = { "python", "c", "cpp", "fortran", "go", "rust", "lua" } })
vim.lsp.enable("hackl")
vim.lsp.inline_completion.enable(true)
```

Neovim plugins that speak ACP, such as CodeCompanion, run Hackl's agent with
`hackl acp`.

## Repository layout

| Path | Contents |
| --- | --- |
| [`cmd/hackl`](cmd/hackl), [`internal`](internal) | The Go program: agent loop, tools, sandbox, MCP client, engine, CLI, web server, ACP and LSP servers. |
| [`web`](web) | The web UI, plain JavaScript with markdown-it and KaTeX vendored, embedded into the binary. |
| [`packages/vscode`](packages/vscode) | The VS Code extension: chat view, annotations, status bar; a client of `hackl acp` and `hackl lsp`. |

## Build and test

```bash
go build ./cmd/hackl   # the program
go test ./...          # the Go tests
npm ci && npm test     # the extension's tests
npm run test:ui        # web UI and chat view in Chromium
npm run package:vsix   # one VSIX per platform, with its binary, in release/
```

`go.mod` requires no module, and the extension ships no `node_modules`.

## Managed local engine

`hackl` can set up and run llama.cpp, or Splash or oMLX on Apple Silicon,
sized to your machine, all on localhost:

```sh
  hackl serve [model]          # foreground engine + both browser UIs
  hackl models                 # catalog, recommendation, installed, selected, active
  hackl models install <model> # download a managed model and its projector
  hackl models remove <model>  # reclaim managed model storage
```

`hackl serve` stays in the foreground and Ctrl+C stops it. Ordinary CLI and
editor clients share one temporary background session, which exits when the
last clean client leaves or about ten seconds after crashed clients stop
heartbeating. The first starter owns the model and launch settings. There is no
installed service, login task, or tray process.

The managed server binds `127.0.0.1` by default, and `--allow-remote` opts into
`0.0.0.0`.

The recommendation is the largest catalog model that fits the memory, and among
those only models with FIM tokens, because autocomplete reuses the chat model.
The workflow decides between the strongest agent model and a Coder model for
autocomplete and chat about code without agent work (`--workflow completion` or
`"workflow": "completion"` in the `engine` block of `~/.config/hackl/config.json`):

| Memory | Agentic (default) | Completion |
| --- | --- | --- |
| 16 GB | Qwen3.5 9B | Qwen2.5 Coder 7B |
| 24 GB | Qwen4 35B-A3B, IQ4_XS | Qwen2.5 Coder 7B |
| 32 GB | Qwen4 35B-A3B, IQ4_XS | Qwen3 Coder 30B-A3B |
| 36 GB or more | Qwen4 35B-A3B, Q4_K_XL | Qwen3 Coder 30B-A3B |

In a single-line FIM test on HumanEval (1033 gaps, llama.cpp, Q4), Qwen3 Coder
30B-A3B filled 92.2 % of the gaps correctly, Qwen2.5 Coder 7B 91.0 % and Qwen3.5
9B 86.2 %.

Memory means RAM on a Mac or CPU. With a CUDA or ROCm GPU it is the VRAM or half
the RAM, whichever is larger.

Qwen4 35B-A3B is a mixture-of-experts model with 3B active parameters. Its
n-gram table (11.5 GB) stays on the SSD and is read row by row per token, so
20.5 GB (IQ4_XS) or 24.7 GB (Q4_K_XL) stay resident. Knobs (context, KV quant,
mmproj, threads, ...) default from the probe and are overridable per model.

Unsloth measured IQ4_XS at 95.2 % and Q4_K_XL at 95.0 % accuracy against
95.3 % for BF16, so the 4 GB less memory cost nothing measurable.

On a Mac with Apple Silicon and macOS 26.4 or later, Hackl runs Qwen4, Qwen3.8
27B and Qwen3.6 35B-A3B in [Splash](https://github.com/incoai/splash), which
decodes the same GGUF 2.5 to 5 times as fast as llama.cpp with DFlash2
speculative decoding. Hackl downloads the pinned, sha256-verified release
itself: upstream Splash on an M3 or newer, the community port
[paperniuk/splash](https://github.com/paperniuk/splash) on an M1 or M2.
Upstream Splash also runs Muse Glimmer 1.5 30B, which the port does not yet.
The first start also fetches the model's draft (0.8 GB, Muse Glimmer's 5.5 GB).
Other models run in llama.cpp, and `--runtime llama.cpp` opts out of Splash.

Muse Glimmer 1.5 has no FIM tokens, so it is never the recommendation and
inline completion needs a second model.

On Apple Silicon, `--runtime omlx` (or `"runtime": "omlx"` in the `engine` block
of `~/.config/hackl/config.json`) runs the MLX build of the model in
[oMLX](https://github.com/jundot/omlx) instead of llama.cpp. Install oMLX with
`brew install jundot/omlx/omlx`.

Hackl downloads models from Hugging Face itself, resuming an interrupted
download, and sends `HF_TOKEN` when it is set. `hackl models` lists the catalog and
names the recommended model for this machine.

VS Code starts or joins the session on demand. Use **Hackl: Local Server:
Download Model** to prefetch a model with confirmation, visible progress, and
cancellation. The command can select the downloaded model for the next start.
Its server status item directly toggles the global, persistent
`hackl.engine.enabled` setting. Turning it off releases VS Code's lease without changing autocomplete, other clients,
manual `hackl serve`, LM Studio, oMLX, Ollama, or remote providers. See
[`docs/setup-llamacpp.md`](docs/setup-llamacpp.md).

## Remote endpoints (OpenRouter)

The default is keyless and local. For a hosted gateway like OpenRouter, set the
endpoint, model, and an API key. The CLI reads the key from `HACKL_API_KEY`, the
`apiKey` config field, or `--api-key`:

```sh
export HACKL_API_KEY="sk-or-..."
hackl --endpoint https://openrouter.ai/api/v1 --model qwen/qwen3-coder:free "explain this repo"
```

In VS Code, set `hackl.endpoint` and `hackl.model`, then run `Hackl: Set API
Key`. The key is stored in VS Code SecretStorage, never in settings.json. Free
models are rate-limited, and deep Agent or Yolo turns spend many requests, so
they can exhaust a daily quota. See
[`docs/setup-openrouter.md`](docs/setup-openrouter.md).

## Codex backend (optional)

Hackl can use [OpenAI Codex](https://developers.openai.com/codex/) instead of a
local or OpenRouter model. It does not bundle Codex: it drives your own installed
Codex CLI through its `app-server` interface, with your own Codex authentication.

Install the Codex CLI and authenticate, then:

```sh
hackl --codex "explain this repo"            # use Codex for the terminal CLI
hackl --codex --model <codex-model> "..."    # pick a Codex model
```

In VS Code, run `Hackl: Select Backend` and choose Codex (or `Hackl: Log in to
Codex`). Codex answers as the model, while Hackl runs the tools.

OpenAI [recommends API-key authentication for programmatic use](https://developers.openai.com/codex/auth),
while `codex login` (your ChatGPT plan) also works for personal use. Your Codex usage
is governed by [OpenAI's terms](https://openai.com/policies/service-terms/) and
you are responsible for complying with them, including not exposing Codex
execution in untrusted or public environments.

## License

MIT. See [`LICENSE`](LICENSE). Third-party notices for the bundled dependencies
are in [`THIRD_PARTY.md`](THIRD_PARTY.md).
