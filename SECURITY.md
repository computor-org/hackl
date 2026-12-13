# Security

## Reporting a vulnerability

Report privately through GitHub Security Advisories on this repository
("Report a vulnerability" under the Security tab). Do not open a public issue for
a sensitive report. Include reproduction steps and affected versions.

Fixes land in the latest release, and older releases are not patched.

## Operating Hackl safely

- **The GUI server is loopback-only.** `hackl serve` binds `127.0.0.1`, mints a
  per-launch random token, and rejects requests whose `Host` or `Origin` is not
  loopback (defense against DNS-rebinding and cross-site access). Treat the
  printed URL as a credential: it carries the token. Do not paste it into chats,
  issues, or logs.
- **Yolo mode runs any command with no approval.** It is off by default and
  requires `--allow-yolo` on the server or the explicit Yolo mode in the GUI.
  Every yolo command is written to the server's audit output. Use it only in a
  disposable workspace, and prefer agent mode, where commands run in the sandbox
  and git commands that change history ask first.
- **API keys stay server-side.** A configured `apiKey` (e.g. OpenRouter) is sent
  only to the model endpoint, never to a browser client, and is stripped from
  the environment handed to MCP child processes. Keep keys in `HACKL_API_KEY` or
  `~/.config/hackl/config.json`, not in a repo-local file.
- **No telemetry.** The only outbound traffic is the configured model endpoint,
  read-only local-server probes, the MCP servers you configure, and (only when you
  start a managed session) the pinned llama.cpp release and the model you choose,
  as GGUF or, for oMLX, as MLX build.
- **Managed engine.** `hackl serve` and automatic client sessions bind llama.cpp
  or oMLX to `127.0.0.1`, and `--allow-remote` opts into `0.0.0.0` with a warning. The llama.cpp binary is a pinned,
  sha256-verified download, checked against an in-repo table. Model weights are pulled from Hugging Face and carry their own
  licenses, surfaced on first download. An already-running server is adopted
  read-only. Managed automatic sessions stop after their last client lease, and
  foreground sessions stop on Ctrl+C.
  llama.cpp's own web UI is served unauthenticated on the loopback port, so do not
  expose it via `0.0.0.0`.

## Supply chain

- The `hackl` program is built from Go's standard library alone: `go.mod`
  requires no module, and a test keeps it so.
- The VS Code extension ships no `node_modules`. Its development tools install
  from a committed lockfile (`npm ci`) with npm 11, which honors the
  `allowScripts` allowlist. CI fails on a high-severity advisory and pins
  GitHub Actions to commit SHAs.
