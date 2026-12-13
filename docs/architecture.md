# Hackl Foundation

Hackl is one Go program, `hackl`, built from the standard library alone. Every
frontend runs the same agent through it:

| Frontend | Speaks to the agent through |
| --- | --- |
| CLI (`hackl`, `hackl review`) | the agent package directly |
| Web UI (`hackl serve`) | a loopback WebSocket, `internal/server` |
| VS Code, Zed, other ACP clients | the Agent Client Protocol on stdio, `hackl acp` |
| Inline completion in any LSP client | `textDocument/inlineCompletion`, `hackl lsp` |

The packages under `internal/`:

- `chat` owns the OpenAI-compatible `/chat/completions` contract, native tool
  calls included, and `codex` the Codex app-server backend.
- `engine` owns endpoint discovery, the managed llama.cpp or oMLX server and
  the lease coordinator.
- `prompt` assembles the system prompt, instructions, skills and editor context.
- `agent` owns the tool loop: native calls, several per answer, with reads and
  searches of one answer run in parallel, and the text protocol as fallback.
- `tools`, `edit`, `policy` and `sandbox` own file tools, edit matching, the
  command policy and isolation; `mcp` the MCP client; `checkpoint` undo.
- `fim` and `lsp` own inline completion; `acp` and `server` the editor and web
  protocols; `jsonrpc` the JSON-RPC connection they share.

Hackl's broader product role is the missing local Copilot layer: a policy-safe
VS Code assistant that grows from chat into autocomplete, edit mode, and agent
mode without requiring the GitHub Copilot extension or a hosted service.

Hackl is designed as a production tool with a visible learning ladder: users can
work directly, but the same Ask -> Autocomplete -> Edit -> Work -> Agent ->
Review progression can be surfaced by Computor for teaching.

## Backend Boundary

Hackl supports only OpenAI-compatible local or self-hosted endpoints. Without
configuration it probes these in order:

- llama.cpp: `http://localhost:8080/v1`, then `:8081`
- LM Studio: `http://localhost:1234/v1`
- oMLX: `http://localhost:8000/v1`
- Strata: `http://localhost:8095/v1`
- Ollama: `http://localhost:11434/v1`

A configured endpoint, including a routed multi-model gateway, replaces the
probe.

Users configure `hackl.endpoint` for the non-autocomplete modes. Hackl
also exposes `hackl.autocomplete.endpoint` and `hackl.autocomplete.model` for a
dedicated FIM endpoint. If the autocomplete endpoint is empty, Hackl reuses the
configured or auto-discovered chat endpoint and carries `hackl.model` into the
FIM request. Known Qwen, CodeGemma, and CodeLlama model names determine their
FIM dialect directly, and unknown models fall back to a `/tokenize` probe.
Bare server URLs are normalized to their OpenAI-compatible `/v1` base, while
an explicitly supplied path such as OpenRouter's `/api/v1` is preserved.

The VS Code frontend asks once before chat sends context to a configured
non-loopback endpoint. Approval is stored per exact endpoint in extension
global state and can be revoked with `Hackl: Forget Trusted Remote Endpoints`.
The extension listens for endpoint and model configuration changes, invalidates
connection caches, synchronizes the stored backend selection, and republishes
chat/status state. The settings editor and chat dropdown therefore operate on
the same `hackl.model` value without requiring a manual reconnect.

Local servers are keyless. For an authenticated gateway (e.g. OpenRouter), Hackl
sends a Bearer token on each chat request. The CLI reads it from `HACKL_API_KEY`,
the `apiKey` config field, or `--api-key`, and the VS Code extension stores it in
SecretStorage via `Hackl: Set API Key`, never in settings.json.

No provider-specific adapters, API presets, or custom history layer belong in
this phase. A generic Bearer token for OpenAI-compatible gateways is supported
(see above), but it is not a per-provider integration.

## Managed local engine

`internal/engine` is one manager shared by the CLI, the editors and the web
server. It probes hardware, recommends a model (the largest catalog model with
FIM tokens that fits), resolves or downloads a pinned, sha256-verified llama.cpp
build, downloads a GGUF from Hugging Face into the shared cache, and supervises
the process. An older managed build is
replaced by the pinned one on the next start that may download. On Apple
Silicon with macOS 26.4 or later, the models Splash serves run in a pinned,
sha256-verified Splash release on the same GGUF, and the `omlx` runtime starts
oMLX with the MLX build of the model instead.

It binds `127.0.0.1` by default and composes the launch flags (context,
n-cpu-moe, KV quant, flash-attn, sampler preset, MTP and mmproj) from the probe.
Models with an n-gram table (Qwen4) add `--load-mode mmap --lazy-mode on -ot
per_layer_token_embd=CPU`, so the table is read from the SSD per token instead
of staying resident.
A versioned per-user Unix socket coordinator (Windows 10 and later have Unix
sockets too) atomically elects one owner. `hackl serve` hosts it in the
foreground, while CLI and editor clients use heartbeating leases. An automatic host stops after its last lease,
while a foreground host stops only on its terminal signal. Model and launch
state never change under a live owner.

An already-running server is adopted read-only and external servers are never
killed. Durable settings live as an `engine` block in
`~/.config/hackl/config.json` (overrides only, defaults are recomputed at each launch).
The model cache (`~/.cache/llama.cpp`) and install dir (`~/.local/llama.cpp`)
match the conventions of an existing manual/slopcode-infra install, so they
interoperate. No OS service, login task, or system tray is installed.

## Context And Tools

Hackl now keeps the default prompt small. A normal chat turn includes:

- active/open file paths
- active cursor line and column
- selection range and selected text capped at 4000 characters
- explicit context targets when present
- recent chat transcript
- a compact `HACKL_TOOL` contract.

It does not include open-file bodies by default. If the model needs code, it
must request:

```text
HACKL_TOOL {"name":"read_file","path":"src/file.ts","offset":1,"limit":120}
```

Hackl has six capability levels:

- Ask: bounded `read_file` only.
- Autocomplete: inline FIM suggestions only.
- Edit: `read_file` plus exact `replace_text` edits.
- Work: search, read, and edit without shell commands.
- Agent: workspace access plus structured commands under the command policy.
- Yolo: workspace access plus any shell command, with the command policy and per-command approval turned off. The user owns the risk.

Commands in Agent and Yolo mode pass through `internal/sandbox` before they start.
`auto` wraps them in bubblewrap on Linux and WSL2 (root bound read-only,
workspace and temp writable at their real paths, same uid, optional
`--unshare-net`) and in a Seatbelt profile on macOS (writes denied outside the
workspace and temp, optional network denial except localhost). `wrapper`
prefixes a configured argv instead. `internal/policy` decides per command:
inside the sandbox every command line runs except git commands that change
history, which ask. Without a sandbox read-only commands run, risky ones ask
with a warning, a chain of plain commands is judged command by command, and
everything else asks. Approvals cover a command prefix once, for the
process lifetime, or permanently in `commands.allow` of the user config
(`internal/policy/approvals.go`). Sandbox settings, `privatePaths` and `commands.allow`
come from user settings only. `internal/config/privacy.go` refuses a turn when the backend is
remote and the workspace lies under a private path. The Codex backend starts
its threads with `sandbox: read-only` and `approvalPolicy: never`, because
Hackl runs the tools itself.

Modes control capability only. `/review` asks for a `hackl-annotations` JSON
block. `prompt.ParseAnnotations` checks it against the targets, and VS Code
shows the result as comment threads. ACP sessions keep the conversation and
save it like CLI sessions (`internal/sessions`) unless `persistSessions` is
off. `session/load` continues it after the editor restarts the binary.

Current context target kinds are:

- `source-range`
- `staged-changes`
- `commit`
- `markdown-section`

`replace_text` matches every hunk against the file as it is, applies them
all or nothing and refuses overlapping hunks. Hunks that only match one after
another are applied in that order. Each hunk first looks for the exact text. If that fails, it compares
whole lines ignoring trailing spaces, then a constant indentation shift (and
re-indents `new_text`), then curly quotes and dashes, and finally strips
`read_file` line numbers copied into the hunk. Each step needs a unique match,
and the result names the step used. A miss quotes the closest file lines.
`create_file` also rewrites an existing file of at most 400 lines, or of any
length when `create_file` wrote it in this session, unless the content elides
code.

Tool paths are constrained to real workspace paths after symlink resolution.
File reads and searches skip binary files and files over the tool size limit.
Tool results are returned as `HACKL_TOOL_RESULT` user messages. The history
keeps the tool calls and results of the last two turns, each result cut to 2000
characters, because a model that sees earlier answers without their tool calls
starts inventing command output. Older turns keep only the prompt and the
answer. Command output reaches the model as its first and last 6000 characters,
since test runners and compilers print their summary last. Within a turn, once
twelve tool outputs are shown in full, all but the latest six shrink to their
first line, in batches so that a server's prompt cache is rebuilt once per
batch.

Before each model turn, Hackl uses the endpoint's effective context when the
server reports one. A local context setting is only a fallback for servers that
do not expose it. The tool loop compacts at 75% of that effective window. It
asks the same backend for a tool-free factual checkpoint capped at 4096 output
tokens, keeps the latest eight assistant turns, and adds a deterministic
evidence ledger. If the checkpoint request fails, deterministic pruning keeps
the agent moving without sending an oversized prompt.

Portable KV-cache or slot-affinity control is not part of the OpenAI-compatible
contract. The near-term cache strategy is therefore:

- stable system prompt
- small metadata context by default
- no automatic file-body replay across turns
- backend-specific options only behind provider adapters, for example
  llama.cpp prompt-cache or slot controls where available.

## Computor And Luna

Computor's current message views are course/thread scoped and useful for human
communication, but they are not the right generic coding-chat foundation. Hackl
keeps the AI backend, prompt, and context layers separate so Computor or Luna
can later reuse them without inheriting Hackl's webview.

Future integration choices stay open:

- A combined human and AI tutor conversation can route Computor messages into
  the same backend boundary.
- Assignment chat can route `@luna` to the local/BYO AI tutor and `@tutor` to
  the human Computor tutor thread with transcript and assignment context.
- A separate AI assistant panel can stay beside Computor's human message UI.
- VS Code native chat can replace the webview if it fits the desired UX and
  extension API stability.

The invariant is that Computor/Luna integration should depend on backend and
prompt contracts, not on a specific Hackl chat surface.

## Learning-Through-Use Pattern

Hackl should remain a capable production coding assistant. It must not become a
toy tutor or a separate training sandbox.

The product pattern is closer to Syntorial: a tool that teaches a domain by
making the learner use a real instrument. Syntorial teaches synthesizer sound
design through a working synthesizer and staged exercises, and Hackl should teach
AI-assisted coding through a working coding assistant and staged capability
levels.

For Hackl, the stages are:

- Ask: understand code before changing it.
- Autocomplete: accept or reject small local completions.
- Edit: make bounded, inspectable changes.
- Work: coordinate multi-file changes.
- Agent: delegate bounded checks and tool use.
- Review: inspect staged changes, annotations, and commit intent.

Computor/Luna can later turn these stages into curriculum, assignments,
rubrics, and progress tracking. Hackl must expose the underlying workflow events:
selected context, mode used, tool requests, edits, checks, annotations, replies,
review state, and commit/staged context.

The invariant is that Hackl teaches the workflow by being the workflow. Expert
users can move directly to Work or Agent mode, while juniors can be guided
through the same stages explicitly.

## Model Policy

Hackl uses one loaded Qwen model for every mode, autocomplete included. The Qwen
line ships the infill tokens, so the chat server also drives FIM and the user
does not swap models. A second endpoint stays optional for hosts that want lower
keystroke latency from a smaller FIM model, and is required behind chat-only
servers such as Strata.

| Memory | Agentic workflow (default) | Completion workflow |
| --- | --- | --- |
| 4-8 GB | Qwen2.5 Coder 1.5B or 3B | Qwen2.5 Coder 1.5B or 3B |
| 16 GB | Qwen3.5 9B, 6 GB | Qwen2.5 Coder 7B, 4.7 GB |
| 24 GB | Qwen4 35B-A3B IQ4_XS, 20.5 GB | Qwen2.5 Coder 7B, 4.7 GB |
| 32 GB or more | Qwen4 35B-A3B Q4_K_XL, 24.7 GB | Qwen3 Coder 30B-A3B, 17.7 GB |

The completion workflow serves autocomplete and chat about code without agent
work. Coder models fill more FIM gaps correctly and answer without a reasoning
phase, and they run Qwen's Coder sampler (temp 0.7, top-p 0.8, top-k 20, repeat
penalty 1.05) instead of the thinking preset below.

Gemma 4 12B and gpt-oss 20B stay in the catalog as chat-only alternatives. They
have no infill tokens and are never recommended over a model that fits and has.

The agentic models run Qwen's thinking sampler (top-p 0.95, top-k 20, min-p 0,
temperature 0.6 for Qwen3 and 1.0 for Qwen4, as their model cards say). Hackl
asks for medium reasoning effort, and a model without that level, such as Qwen4,
thinks at its own default (high). Thinking has no token cap, because a cap cuts
the reasoning off mid-thought: the 32768-token limit per answer and the
repetition cut end a runaway answer. `hackl.reasoningBudget` sets a cap as a
safety net.

Autocomplete is deliberately narrow: it calls llama.cpp `/infill` first, then
`/completion` and finally `/v1/completions` with the FIM markers in a raw prompt
(LM Studio, oMLX). It remembers the route that answered per server. It detects
Qwen, CodeGemma, and CodeLlama marker dialects and never mutates files. None of
these routes applies the chat template, so FIM never enters a reasoning phase
even on a thinking model.

The prompt window starts at a multiple of 32 lines, so its head stays
byte-identical while the cursor moves and llama.cpp reuses the cached prompt.
Snippets of other files (`input_extra`, the best 40-line window by identifier
Jaccard similarity, as Copilot's neighbor snippets) change only when the active
editor changes or a file is saved, for the same reason. Answers stream, and
the request stops as soon as the shown block is final.

## UI Direction

The default chat UI is a Hackl-owned `WebviewView` contributed to a Hackl view
container. It is designed for the Secondary Sidebar: the same right-side work
area users commonly use for Copilot-style assistants.
VS Code does not let extensions contribute directly to the Secondary Sidebar by
default, so the view must work as a normal contributed view and remain movable
by the user.

The renderer should stay small and local:

- no external network resources
- VS Code theme variables and codicon-compatible layout
- compact TUI-like transcript rather than a web app look
- Markdown rendering for assistant responses
- local LaTeX math rendering for physics and mathematics explanations
- prompt preprocessing/model phase status
- gray reasoning display from `<think>` or reasoning deltas
- estimated input-token/context-window meter
- clear busy/error states, Enter-to-send, and transcript clearing
- compact context controls
- discard-last-annotations control
- future room for `@luna` and `@tutor`.

Native VS Code chat remains a candidate once the product needs deeper built-in
chat affordances. It is an optional bridge, not the default UI, because Hackl
must keep working when GitHub Copilot and hosted AI surfaces are disabled.

The current VS Code docs make the tradeoff explicit: chat participants are for
domain-specific assistants that own prompt handling inside the VS Code chat
experience, while webviews are fully custom UI and should be used sparingly.
For Hackl this means:

- Keep the backend and prompt contracts reusable now.
- Keep the custom webview view while Hackl is a standalone local-first chat
  product.
- Move to a native chat participant if Hackl should live inside VS Code Chat or
  share UI conventions with Copilot-style participants.
- Consider the Language Model Chat Provider API only if Hackl should expose the
  local backend as a VS Code language model for other extensions, not just use
  it internally.

## Release channels

Hackl uses even minor versions for stable releases and odd minor versions for
pre-releases. Versions stay in `major.minor.patch` form because the VS Code
Marketplace does not accept SemVer suffixes:

- `0.3.x`: GitHub and Marketplace pre-release.
- `0.4.x`: stable.

`scripts/release-channel.mjs` validates the package version, GitHub tag, and
GitHub pre-release flag. `npm run package:vsix` builds `hackl` for six platforms
(Linux, macOS and Windows on x64 and arm64) and packs one VSIX per platform
with its binary, adding the Marketplace pre-release marker for odd minor
versions. After the GitHub release artifacts pass, `npm run
publish:marketplace` publishes the same VSIX files using `VSCE_PAT` when set or
the current Microsoft Entra credential otherwise.

## Gates

Required local gates:

```bash
go vet ./... && go test ./...
npm test
npm run test:coverage
npm run test:ui
npm run test:extension
npm run package:vsix
```

CI runs the Go tests on Linux, macOS and Windows, the extension's tests and
coverage, the browser and extension-host smoke tests, and VSIX packaging.
Release builds run the same checks and upload the binaries, the VSIX files and
`SHA256SUMS` to the GitHub release.

## References

- VS Code Chat Participant API:
  `https://code.visualstudio.com/api/extension-guides/chat`
- VS Code Webview API:
  `https://code.visualstudio.com/api/extension-guides/webview`
- VS Code view UX guidelines:
  `https://code.visualstudio.com/api/ux-guidelines/views`
- VS Code Language Model Chat Provider API:
  `https://code.visualstudio.com/api/extension-guides/ai/language-model-chat-provider`
- VS Code extension publishing and `vsce`:
  `https://code.visualstudio.com/api/working-with-extensions/publishing-extension`
- Syntorial:
  `https://en.wikipedia.org/wiki/Syntorial`
