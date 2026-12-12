import { sandboxCommand, resolveMode, DEFAULT_SANDBOX, NODE_SANDBOX_HOST, type SandboxConfig, type SandboxHost, type SandboxedCommand } from "./sandbox";
import { APPROVAL_SCOPES, allowForSession, allowedCommandPrefixes, normalizeApproval, persistAllowedCommand, type ApprovalAnswer, type ApprovalScope } from "./commandApprovals";
import * as path from "node:path";
import { spawn, ChildProcessWithoutNullStreams } from "node:child_process";
import * as fs from "node:fs";
import { StringDecoder } from "node:string_decoder";
import { OutputBuffer, commandResultText } from "./commandOutput";
import { classifyCommand, classifyShellChain, commandLine, commandPrefix } from "./commandPolicy";
import { looksLikeShellLine, parseShellChain } from "./shellChain";
import type {
  CreateFileRequest,
  ReadFileRequest,
  ReplaceTextRequest,
  RunCommandRequest,
  SearchFilesRequest,
  ToolRequest,
  ToolResult,
} from "./tools";

export interface WorkspaceToolOptions {
  maxFileChars: number;
  allowEdits?: boolean;
  allowSearch?: boolean;
  allowCommands?: boolean;
  // Yolo: skip the command policy and per-command approval, and run commands
  // through a shell so operators and pipes work. The caller owns the risk.
  yolo?: boolean;
  // Audit sink for yolo commands. Defaults to a line on stderr so the launching
  // terminal always has a record of what ran with no approval.
  auditCommand?: (line: string) => void;
  requestApproval?: (request: ApprovalPrompt) => Promise<ApprovalAnswer>;
  // Where "always" approvals are read from and written to (tests override it).
  approvalsEnv?: NodeJS.ProcessEnv;
  spawnImpl?: typeof spawn;
  signal?: AbortSignal;
  workspace: WorkspaceToolHost;
  sandbox?: SandboxConfig;
  sandboxHost?: SandboxHost;
}

export interface ApprovalPrompt {
  title: string;
  detail: string;
  approveLabel: string;
  denyLabel: string;
  // For commands: the prefix an approval covers, whether to warn, and which
  // scopes the frontend may offer.
  prefix?: string;
  risky?: boolean;
  scopes?: ApprovalScope[];
  // Leaves the sandbox: never approved by a blanket --yes.
  unsandboxed?: boolean;
}

export interface WorkspaceToolHost {
  root(): string | undefined;
  readFile(request: ReadFileRequest, maxFileChars: number): Promise<ToolResult>;
  searchFiles(request: SearchFilesRequest): Promise<ToolResult>;
  replaceText(request: ReplaceTextRequest): Promise<ToolResult>;
  createFile(request: CreateFileRequest): Promise<ToolResult>;
}

const approvedNoGitRoots = new Set<string>();

export function createWorkspaceToolRunner(options: WorkspaceToolOptions): (request: ToolRequest) => Promise<ToolResult> {
  let noGitApproved = false;
  const workspace = options.workspace;
  if (!workspace) {
    throw new Error("createWorkspaceToolRunner requires a workspace host.");
  }
  return async (request) => {
    if (request.name === "read_file") {
      return workspace.readFile(request, options.maxFileChars);
    }
    if (request.name === "search_files") {
      if (!options.allowSearch) {
        return { ok: false, content: "search_files is not allowed in this mode; Hackl enables it in Ask, Edit, Work, Agent, and Yolo mode." };
      }
      return workspace.searchFiles(request);
    }
    if (request.name === "replace_text") {
      if (!options.allowEdits) {
        return { ok: false, content: "replace_text is only available in Edit, Work, or Agent mode." };
      }
      const approval = await requireGitApproval(workspace, options, noGitApproved);
      if (!approval.ok) return { ok: false, content: approval.content };
      noGitApproved = approval.approved;
      return workspace.replaceText(request);
    }
    if (request.name === "create_file") {
      if (!options.allowEdits) {
        return { ok: false, content: "create_file is only available in Edit, Work, Agent, and Yolo mode." };
      }
      const approval = await requireGitApproval(workspace, options, noGitApproved);
      if (!approval.ok) return { ok: false, content: approval.content };
      noGitApproved = approval.approved;
      return workspace.createFile(request);
    }
    if (request.name === "run_command") {
      if (!options.allowCommands) {
        return { ok: false, content: "run_command is only available in Agent mode." };
      }
      const result = await runCommand(request, workspace, options, noGitApproved);
      if (result.gitApproved) {
        noGitApproved = true;
      }
      return { ok: result.ok, content: result.content };
    }
    return { ok: false, content: "Unsupported tool." };
  };
}

async function runCommand(
  request: RunCommandRequest,
  workspace: WorkspaceToolHost,
  options: WorkspaceToolOptions,
  noGitApproved: boolean,
): Promise<ToolResult & { gitApproved?: boolean }> {
  const root = workspace.root();
  if (!root) {
    return { ok: false, content: "No workspace is open." };
  }
  if (options.yolo) {
    const auditLine = `yolo run_command: ${commandLine(request, true)} (cwd: ${root})`;
    if (options.auditCommand) {
      options.auditCommand(auditLine);
    } else {
      process.stderr.write(`[hackl] ${auditLine}\n`);
    }
    const result = await spawnCommand(request, root, options);
    return { ...result, gitApproved: noGitApproved };
  }
  const sandboxed = resolveMode(options.sandbox ?? DEFAULT_SANDBOX, options.sandboxHost ?? NODE_SANDBOX_HOST) !== "off";
  const env = options.approvalsEnv ?? process.env;
  const policyOptions = {
    workspaceRoot: root,
    packageScripts: packageScripts(root),
    sandboxed,
    allowedPrefixes: allowedCommandPrefixes(env),
  };
  // A line like `cd build && make` runs through the shell once every command
  // in it passes on its own.
  const words = [request.cmd, ...(request.args ?? [])];
  const line = looksLikeShellLine(words) ? words.join(" ") : undefined;
  const chain = line === undefined ? undefined : parseShellChain(line);
  if (line !== undefined && !chain) {
    return { ok: false, content: "Only plain commands joined by &&, ||, ; or | and redirections to files run in Agent mode. $(...), backticks, variables, here-documents and & need Yolo mode." };
  }
  const chainPolicy = chain ? classifyShellChain(chain, policyOptions) : undefined;
  const policy = chainPolicy ?? classifyCommand(request, policyOptions);
  if (policy.decision === "deny") {
    return { ok: false, content: policy.reason };
  }
  const gitApproval = await requireGitApproval(workspace, options, noGitApproved);
  if (!gitApproval.ok) {
    return { ok: false, content: gitApproval.content, gitApproved: gitApproval.approved };
  }
  if (policy.decision === "ask") {
    const prefix = chainPolicy?.prefix || commandPrefix(request);
    const answer = normalizeApproval(await options.requestApproval?.({
      title: policy.risky ? "Run risky command?" : "Run command?",
      detail: `${line ?? commandLine(request)}\n\n${policy.reason}`,
      approveLabel: "Run",
      denyLabel: "Deny",
      prefix,
      risky: policy.risky,
      scopes: APPROVAL_SCOPES,
    }));
    if (!answer.approved) {
      return { ok: false, content: "Command denied by user.", gitApproved: gitApproval.approved };
    }
    if (answer.scope === "session") allowForSession(prefix);
    if (answer.scope === "always") {
      allowForSession(prefix);
      persistAllowedCommand(prefix, env);
    }
  }
  const run = chain && line ? { ...request, cmd: line, args: [] } : request;
  const result = await spawnCommand(run, root, options, Boolean(chain));
  if (sandboxed && !result.ok && looksLikeSandboxDenial(result.content)) {
    return { ...await offerUnsandboxedRetry(run, root, options, result, Boolean(chain)), gitApproved: gitApproval.approved };
  }
  return { ...result, gitApproved: gitApproval.approved };
}

// Exit codes 126 and 127 mean "not executable" and "not found", not a denial.
function looksLikeSandboxDenial(content: string): boolean {
  if (/^exit 12[67]\b/.test(content)) return false;
  return /read-only file system|operation not permitted|permission denied|\bE(?:ROFS|PERM|ACCES)\b|sandbox/i.test(content);
}

// A command the sandbox stopped, such as git push needing ~/.ssh, may run
// outside it once the user agrees. The approval covers this one run.
async function offerUnsandboxedRetry(request: RunCommandRequest, root: string, options: WorkspaceToolOptions, failed: ToolResult, shellLine: boolean): Promise<ToolResult> {
  const answer = normalizeApproval(await options.requestApproval?.({
    title: "Run without the sandbox?",
    detail: `${commandLine(request)}\n\nThe command failed inside the sandbox, which keeps writes in the workspace and hides credentials such as ~/.ssh:\n${failed.content.split("\n").slice(-3).join("\n")}`,
    approveLabel: "Run unsandboxed",
    denyLabel: "Keep the failure",
    risky: true,
    unsandboxed: true,
  }));
  if (!answer.approved) return failed;
  return spawnCommand(request, root, { ...options, sandbox: { mode: "off" } }, shellLine);
}

function spawnCommand(request: RunCommandRequest, cwd: string, options: WorkspaceToolOptions, shellLine = false): Promise<ToolResult> {
  return new Promise((resolve) => {
    const spawnCommandImpl = options.spawnImpl ?? spawn;
    let wrapped: SandboxedCommand;
    try {
      wrapped = sandboxCommand(request.cmd, request.args ?? [], options.yolo === true || shellLine, cwd, options.sandbox, options.sandboxHost);
    } catch (error) {
      resolve({ ok: false, content: error instanceof Error ? error.message : String(error) });
      return;
    }
    const child = spawnCommandImpl(wrapped.command, wrapped.args, { cwd, shell: wrapped.shell });
    let done = false;
    const output = new OutputBuffer();
    const started = Date.now();
    const timeout = setTimeout(() => finish(false, "Command timed out."), request.timeout_ms ?? 120000);
    const abort = () => finish(false, "Command cancelled.");
    options.signal?.addEventListener("abort", abort, { once: true });
    // One decoder per stream, so a UTF-8 character split across chunks survives.
    const stdout = new StringDecoder("utf8");
    const stderr = new StringDecoder("utf8");
    child.stdout.on("data", (chunk: Buffer) => output.append(stdout.write(chunk)));
    child.stderr.on("data", (chunk: Buffer) => output.append(stderr.write(chunk)));
    child.on("error", (error) => finish(false, error.message));
    child.on("close", (code) => finish(code === 0, commandResultText(`exit ${code ?? "unknown"}`, wrapped.label, (Date.now() - started) / 1000, output)));

    function finish(ok: boolean, content: string): void {
      if (done) return;
      done = true;
      clearTimeout(timeout);
      options.signal?.removeEventListener("abort", abort);
      killChild(child);
      resolve({ ok, content });
    }
  });
}

async function requireGitApproval(
  workspace: WorkspaceToolHost,
  options: WorkspaceToolOptions,
  alreadyApproved: boolean,
): Promise<ToolResult & { approved: boolean }> {
  const root = workspace.root();
  if (!root || findGitRoot(root) || alreadyApproved || approvedNoGitRoots.has(root)) {
    return { ok: true, content: "", approved: alreadyApproved };
  }
  const { approved } = normalizeApproval(await options.requestApproval?.({
    title: "Workspace is not a Git repository",
    detail: "Hackl cannot rely on Git diff/history to review or recover changes in this workspace. Continue?",
    approveLabel: "Continue",
    denyLabel: "Cancel",
  }));
  if (approved) {
    approvedNoGitRoots.add(root);
    return { ok: true, content: "", approved: true };
  }
  return { ok: false, content: "Action cancelled because the workspace is not a Git repository.", approved: false };
}

function findGitRoot(start: string): string | undefined {
  let current = path.resolve(start);
  while (true) {
    if (fs.existsSync(path.join(current, ".git"))) {
      return current;
    }
    const parent = path.dirname(current);
    if (parent === current) return undefined;
    current = parent;
  }
}

function packageScripts(root: string): Set<string> {
  try {
    const raw = fs.readFileSync(path.join(root, "package.json"), "utf8");
    const parsed = JSON.parse(raw) as { scripts?: Record<string, unknown> };
    return new Set(Object.entries(parsed.scripts ?? {})
      .filter(([, value]) => typeof value === "string")
      .map(([name]) => name));
  } catch {
    return new Set();
  }
}

function killChild(child: ChildProcessWithoutNullStreams): void {
  if (!child.killed && child.exitCode === null) {
    child.kill();
  }
}
