# Changelog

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
