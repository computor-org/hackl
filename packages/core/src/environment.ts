import * as os from "node:os";
import * as path from "node:path";
import type { PromptMode } from "./prompt";
import { DEFAULT_SANDBOX, NODE_SANDBOX_HOST, resolveMode, type SandboxConfig } from "./sandbox";

// What the model cannot see but needs to pick commands that work: the system,
// the shell and what the sandbox allows. It goes into the system prompt and
// changes at most daily, so the cached prompt prefix stays valid.
export function environmentBlock(mode: PromptMode, root: string | undefined, sandbox: SandboxConfig = DEFAULT_SANDBOX, now = new Date()): string {
  const lines = [
    "environment:",
    `- system: ${osName()} ${os.arch()}, shell ${path.basename(process.env.SHELL || (process.platform === "win32" ? "cmd.exe" : "sh"))}`,
    `- date: ${now.toISOString().slice(0, 10)}`,
    `- workspace: ${root ?? "none"}`,
  ];
  if (mode === "agent" || mode === "yolo") lines.push(`- commands: ${sandboxSummary(sandbox)}`);
  return lines.join("\n");
}

function sandboxSummary(sandbox: SandboxConfig): string {
  const mode = resolveMode(sandbox, NODE_SANDBOX_HOST);
  if (mode === "off") return "no sandbox";
  if (mode === "wrapper") return `run through ${sandbox.wrapper?.[0] ?? "a wrapper"}`;
  const network = sandbox.network === false ? "no network" : "network on";
  return `sandboxed (${mode}): writes only in the workspace and temp folders, .git/hooks and credentials such as ~/.ssh blocked, ${network}`;
}

function osName(): string {
  if (process.platform === "darwin") return "macOS";
  if (process.platform === "win32") return "Windows";
  return os.release().toLowerCase().includes("microsoft") ? "Linux (WSL2)" : "Linux";
}
