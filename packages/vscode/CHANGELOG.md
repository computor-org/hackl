# Changelog

## 0.10.2

- The CLI has an install script for Linux and macOS (`curl -fsSL https://raw.githubusercontent.com/computor-org/hackl/main/scripts/install.sh | sh`) and one for Windows PowerShell (`install.ps1`). A `hackl` installed that way checks for a new release once a day in the background and uses it from the next start. `hackl update` updates at once, and `HACKL_DISABLE_AUTOUPDATE=1` turns the daily check off.
- The VS Code extension always runs the `hackl` it ships, unless `hackl.binaryPath` names another one, so a `hackl` on `PATH` no longer changes what the extension runs.

## 0.10.1

- Tool output inside a turn stays whole again. Shrinking older output to its first line made the model read the same file sections again: on 20 FortBench tasks it needed 1.7 times as many model requests. With whole output it needs 27% fewer requests than 0.10.0.

## 0.10.0

- The terminal shows answers formatted: headings, bold, lists, quotes and links in color, tables fitted to the window, highlighted code, and LaTeX as Unicode with fractions, sums and matrices laid out over several lines. Piped output, `--json` and `NO_COLOR` keep the raw text.
- The web UI and the VS Code chat highlight code, add a copy button to each code block, render `\(…\)` and `\[…\]` math, and leave prices such as `$5 and $10` as text. Multi-line `$$` formulas in the chat no longer break.
- The agent spends fewer tokens on long tasks: old tool output inside a turn shrinks to its first line, the prompt asks for the smallest change and the cheapest check of every case the task names, and commands are known to start in the workspace.
- `replace_text` matches every edit against the file as the model read it, and refuses overlapping edits.
- VS Code settings you never set no longer override `~/.config/hackl/config.json`.
- VS Code chats are kept and saved by the binary in the CLI's session format, so `hackl --resume` sees them, and a chat continues after a settings change restarts the binary. With `persistSessions` on, all chats are saved, not only reviews.
- The VS Code extension takes review annotations, git targets, the review prompt, endpoint checks, approvals, backends and model labels from the binary instead of computing them itself. A trusted remote endpoint saved without `/v1` asks for trust once more.
- The walkthrough links to the LM Studio and Ollama guides work again.

## 0.9.6

- Inside the sandbox, Agent mode runs every command without asking, including here-documents, variables and `$(...)`. Only git commands that change history still ask, because `/undo` restores files but not history.
- The shell tool is `bash` with `command` and `timeout` in seconds, and `read_file` takes `offset` and `limit`, the names models know from other agents. The old names still work.
- `create_file` replaces an existing file without a flag. A file over 400 lines that it did not write itself still needs `replace_text`.
- File tools also write in the temp folders, such as `/tmp`, so scratch tests stay out of the project.
- A tool call whose arguments run away is cut and the model is told: file writes at 40,000 characters, tools without free text such as `read_file` at 1,000.
- `replace_text` takes one shape: a path and a list of edits.
- Agent and Yolo mode send no file list with the first message, and leave out `search_files` because the model searches in the shell.
- In the web UI a prompt sent right after an answer is no longer refused with "A turn is already running".

## 0.9.5

- A command line with quotes in `run_command`, such as `grep -n "a b" file`, runs as it reads. Before, Hackl took the whole line as the name of a program and failed.
- Inside the sandbox, a line Hackl cannot check, such as one with variables or a here-document, asks once for approval instead of being refused.
- A path outside the workspace gets an error that says scratch files belong in the workspace too.

## 0.9.4

- `hackl doctor` shows the machine, the runtime and model Hackl would start, the installed models and the running server. Before, the word started an agent turn.
- Your and the project's instruction files go into the system message once, instead of into every question: a conversation sends them once rather than with each of its last turns, and the answer follows the language of the question more often when the instructions are partly in another language.
- `hackl review` prints its findings as `file:line severity: message` lines instead of the JSON block meant for editors.
- `hackl doctor` and the help name Splash, and no longer suggest oMLX on a Mac that runs Splash.

## 0.9.3

- Autocomplete in VS Code no longer spins forever: starting the local model runs once in the background, and typing, which cancels each suggestion request, no longer aborts it. The status bar shows the model start with Splash's or llama.cpp's own progress, and nothing spins before the first suggestion in a file.
- A server that stops because its last client left is no longer mistaken for a crash and started again.

## 0.9.2

- Autocomplete in the middle of a line stays on that line: inside brackets it joins an argument the model spreads over several lines, as in `sum((x for x in values if x % 2 == 0))`, drops leading spaces the model adds, and drops a repeat of the text before the cursor (`area = area = ...`).
- A local server that crashes while `hackl serve` or an editor owns it starts again, at most three times in ten minutes, and a running agent turn continues after its retries.

## 0.9.1

- Autocomplete works with a server that `hackl serve` started, and with one VS Code starts: it uses the running server with its model name, which picks the FIM format, instead of guessing from a fixed list of ports.
- Autocomplete that found no server tries again after 10 seconds instead of staying off until VS Code reloads.

## 0.9.0

- Hackl is now one program, `hackl`, written in Go with no dependency beyond its standard library. The CLI needs no Node.js, and the release carries a binary for Linux, macOS and Windows on x64 and arm64. The VS Code extension ships the binary for its platform.
- The model calls tools natively when the server supports it, several at once, and Hackl runs the reads and searches of one answer in parallel. Servers without tool calls get the text protocol as before, and Hackl switches to it by itself when a server refuses tool definitions.
- Editors besides VS Code: `hackl acp` speaks the Agent Client Protocol (Zed, Neovim plugins) and `hackl lsp` serves inline completion to any LSP client, Neovim 0.12 and later included.
- The model thinks before it answers by default, at medium effort, or at the model's own default where it has no medium level (high for Qwen4), and sees its earlier reasoning of the turn again, so it continues its plan. `hackl.reasoningEffort` (`--effort`) sets low, medium, high, xhigh or off, and a level the server does not know falls back to the default. Before, Hackl turned thinking off unless `hackl.enableThinking` was set. An answer may be 32768 tokens long, thinking included, instead of 16384. `hackl.reasoningBudget` now sets no cap by default, also for the llama.cpp server Hackl starts, which runs Qwen4 at its model card's temperature 1.0.
- A request that fails before its answer starts, because the server is restarting, overloaded or briefly unreachable, is sent again up to four times over 15 seconds instead of ending the agent turn.
- On a Mac with Apple Silicon and macOS 26.4 or later, Hackl runs Qwen4 in Splash, which decodes 2.5 to 5 times as fast as llama.cpp. Hackl installs the pinned release itself, the M1/M2 port on older chips. A 32 GB Mac now gets Qwen4 IQ4_XS, which scores like Q4_K_XL with 4 GB less memory.
- While a local server starts, its own output appears in the CLI, the VS Code progress notification and output channel, and the web UI: loading, downloads it makes itself, calibration and errors. Hackl's downloads show their progress there too.
- Autocomplete works with servers that follow the OpenAI limit of four stop strings, such as Splash.
- The context window is the one the server reports, also for vLLM, oMLX and other servers that name it in their model list, and 131072 tokens when the server names none, instead of 32768. `hackl.maxContextTokens` now caps the server's window.
- `hackl serve --open` replaces the desktop app, and the web UI is built into the binary.
- Models download from Hugging Face without the Hugging Face CLI, and resume after an interruption.
- On Windows, chains of commands are checked the way cmd.exe reads them, and `dir` and `type` run.

## 0.8.1

- A local model no longer repeats the same text until its context is full: Hackl stops sending a fixed temperature, so the server's sampling defaults apply, caps an answer at 16384 tokens, and cuts an answer whose end repeats itself and lets the model continue.

## 0.8.0

- Autocomplete suggests a whole block after a block opener or on an empty line and one line elsewhere, stops as soon as the block ends, and keeps a shown suggestion while you type it out. Code from similar open files of the same language goes into the prompt. `hackl.autocomplete.multiLine` (`auto`, `always`, `off`), `contextFiles` and `disabledLanguages` are settings. The indentation on an empty line is no longer doubled.
- The agent works faster and gives up less often: it may chain plain commands (`cd build && make -j4`, `grep -n x src/*.f90 | head`), each command checked on its own, a file read says how long the file is, a repeated call gets a hint instead of ending the turn, and the agent verifies every case the task names before it stops. On a FortBench Fortran task this halved the model requests.
- A conversation keeps its server: Hackl sends a session id, so gateways such as Slopgate reuse the prompt cache instead of recomputing the prompt for every request.
- `/undo` in the CLI, VS Code and the web UI puts back the files the last agent turn changed. Your own Git repository is not touched.
- Edits that differ from the file only in indentation, trailing spaces, quote style or copied line numbers are applied, and a failed edit shows the closest lines. Small files can be rewritten whole.
- In VS Code, errors the language server reports after an agent edit go back to the agent.
- Images reach multimodal models: `@shot.png` in the CLI, paste or drop in VS Code, attach in the web UI, and image files the agent opens. PDFs are read as text when poppler is installed.
- Hackl follows your own `AGENTS.md` (Hackl's, Codex's or Claude Code's), the project's from the repository root down, and loads skills from `SKILL.md` folders.
- MCP servers in `~/.config/hackl/config.json` also serve the web UI and the desktop app. An MCP tool can be allowed for the session or always.
- The sandbox keeps `.git/hooks`, `.git/config`, `.hackl` and `.vscode` read-only and hides credentials such as `~/.ssh`, also on macOS. A command the sandbox blocked can run once outside it after you agree.
- Re-running the same test after each fix no longer ends the agent turn, and command output keeps its end, where test runners report failures.
- With `--codex` the CLI no longer waits for a local server and exits after the answer; VS Code no longer leaves a Codex process behind per prompt.
- Approvals always offer Deny and shrink to their outcome once answered. The web UI's engine panel can be closed again.

## 0.7.2 pre-release

- Agent commands run in a sandbox by default: bubblewrap on Linux and WSL2, Seatbelt on macOS, or a wrapper such as WSL2 or an Incus container (`hackl.sandbox.*`). Writes stay in the workspace and temp folders, and the network can be switched off.
- A command can be allowed once, for the session or always, by its prefix such as `git push`. `rm`, `sudo` and `curl` can be approved too, with a warning. Read-only commands and, in the sandbox, build and test commands run without asking.
- Folders in `hackl.privatePaths` are never sent to a remote backend.
- `AGENTS.md` or `CLAUDE.md` in the workspace root guides the agent.
- The CLI saves its conversations: `hackl --continue` and `hackl --resume`.
- One `replace_text` call can change several places in a file, as one undo step.
- NVIDIA machines, WSL2 included, get the CUDA build of llama.cpp. LM Studio's loaded chat model is picked instead of an embedding model.
- The agent no longer invents command output in later turns, and tool calls in other agents' formats work instead of showing up as raw text.
- The Codex backend shows Codex's own error message.

## 0.7.1 pre-release

- MoE models such as Qwen3 Coder 30B-A3B keep their experts on the GPU when they fit the VRAM, and the VRAM of several GPUs is added up. On two RTX 5060 Ti the 30B decodes at 124 instead of 3.5 tok/s.
- The chat lists the server's models right after the managed server is started from the status item or the command.

## 0.7.0 pre-release

- Autocomplete works with LM Studio and oMLX. Hackl sends the FIM prompt to `/v1/completions` when a server has no llama.cpp `/infill`.
- Hackl finds oMLX (port 8000), Strata (8095) and Ollama (11434) without configuration.
- New models: Qwen4 35B-A3B, whose n-gram table stays on the SSD (IQ4_XS for 24 GB, Q4_K_XL for 32 GB), Qwen3 Coder 30B-A3B and Qwen3.6 35B-A3B. The recommended model always supports autocomplete.
- `--workflow completion` picks a Coder model for autocomplete and chat about code without agent work.
- `--runtime omlx` runs MLX models through oMLX on Apple Silicon (`brew install jundot/omlx/omlx`).
- `hackl models` names the recommended model and missing tools. `hackl models install` selects the installed model, and Hackl starts an installed model instead of downloading the recommended one.
- llama.cpp b13171. The managed install works again on Linux, where broken library links made llama-server crash or fail to start.
- Hackl no longer depends on the MCP SDK or `ws`. The MCP client and the WebUI's WebSocket server are its own code.

## 0.6.0

This is the stable release of everything in 0.5.0, plus two fixes.

- Inline autocomplete now works with an endpoint that requires an API key. It reuses the key you stored with "Hackl: Set API Key" whenever it uses the same endpoint as the chat, and it no longer fails with HTTP 401. A separate autocomplete endpoint never receives the chat key.
- A configured endpoint that lists its models slowly no longer makes the chat fall back to the placeholder model "local-model". Hackl now waits up to 5 seconds for the list. If it still does not arrive, the error names the endpoint and tells you to set the model (`hackl.model`, `--model` or `HACKL_MODEL`).

## 0.5.0 pre-release

- Formulas in the chat keep their layout again (superscripts and fractions were flattened).
- The agent can create new files (`create_file`); a missing file is reported as missing; Ask and Edit mode can list folders and search.
- "Hackl: Review Staged Changes" starts the review directly, and the raw annotation block is no longer shown.
- The web UI (`hackl serve`) renders markdown and formulas like the VS Code chat.
- `hackl serve` uses a configured endpoint without starting or downloading an engine.
- Model discovery sends the API key, so endpoints that require one work without setting a model by hand.
- Autocomplete falls back to `/v1/completions` when the llama.cpp fill-in-the-middle routes are missing.
- Errors are shown once and name the endpoint for connection and key problems; failed tool calls are reported.
- Requires Node.js 22 or newer for the CLI and VS Code 1.139 or newer for the extension.

## 0.4.0

First stable release of the 0.4 line. It includes the local-first agent, CLI,
managed llama.cpp engine, VS Code chat and autocomplete, and the repaired
release UI smoke test.

## 0.3.7 pre-release

- Default the VS Code chat mode to Agent, matching the CLI and browser server.
- Remember the selected chat mode across VS Code webview reloads.

## 0.3.6 pre-release

- Make Agent mode inspect the workspace before answering orientation questions.
- Use the shared core session loop in VS Code, CLI, and server paths.
- Keep workspace listings filename-only and reuse repeated orientation searches.

## 0.3.5 pre-release

- Add a Hackl chat button alongside Claude Code and Codex in the Secondary Side Bar.
- Fall back to an Activity Bar button on older VS Code and compatible forks.

## 0.3.4 pre-release

- Respect the live context reported by llama.cpp or LM Studio over local overrides.
- Automatically compact long agent tool histories below 75% of the effective context.
- Keep recent turns, bounded factual checkpoints, and deterministic evidence when compaction fails.

## 0.3.3 pre-release

- Add an explicit VS Code model-download flow with confirmation, progress, and cancellation.
- Let model selection configure the next start without silently downloading or starting it.

## 0.3.2 pre-release

- Use lazy managed-engine startup and add an explicit start command.
- Add `hackl models install` and show the selected engine model in CLI output.
- Update the managed llama.cpp release to b10488 and use Q8 KV defaults.

## 0.3.1 pre-release

- Offer to reload the VS Code window when an update leaves the managed-server
  setting temporarily unregistered.

## 0.3.0 pre-release

- Added a managed local llama.cpp setup with hardware-aware model selection.
- Added `hackl serve` for an explicit foreground server and browser UI.
- CLI, VS Code, and desktop now share one temporary client-owned server.
- Added a persistent VS Code status-bar toggle for managed local startup.
- Simplified model commands to `hackl models` and `hackl models remove`.

## 0.2.1

- Security and packaging fixes.
