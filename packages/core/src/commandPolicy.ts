import * as path from "node:path";
import type { RunCommandRequest } from "./tools";
import type { ShellChain } from "./shellChain";

export type CommandDecision = "allow" | "ask" | "deny";

export interface CommandPolicyResult {
  decision: CommandDecision;
  reason: string;
  // Asks even when it looks routine; the prompt shows the reason as a warning.
  risky?: boolean;
}

export interface CommandPolicyOptions {
  workspaceRoot: string;
  packageScripts: Set<string>;
  // Build and test commands write; they run without asking only when the OS
  // sandbox confines those writes to the workspace.
  sandboxed?: boolean;
  // Command prefixes the user allowed for this session or in their config.
  allowedPrefixes?: ReadonlySet<string>;
}

// Not blocked, but never allowed without the user: each run asks, and the
// prompt says why the command is risky.
const DANGEROUS = new Set([
  "rm", "rmdir", "del", "erase", "format", "sudo", "su", "chmod", "chown",
  "dd", "mkfs", "diskpart", "shutdown", "reboot", "curl", "wget",
]);

const SHELL_TOKENS = ["&&", "||", ";", "|", "|&", "&", "`", "$(", ">", "<", "\n", "\r"];
const GIT_READ_ONLY = new Set(["status", "diff", "log", "show"]);
const GIT_DESTRUCTIVE = new Set(["clean", "reset", "checkout", "restore", "rm", "rebase"]);
const PACKAGE_INSTALLS = new Set(["install", "i", "add", "ci", "update", "upgrade"]);
// branch, tag and remote also delete and rename, so they still ask.
const GIT_READ_ONLY_EXTRA = new Set(["blame", "grep", "ls-files", "rev-parse", "describe", "shortlog"]);
const READ_ONLY = new Set([
  "ls", "cat", "head", "tail", "wc", "pwd", "echo", "grep", "egrep", "rg", "diff", "which", "file", "stat",
  "tree", "sort", "uniq", "cut", "basename", "dirname", "realpath", "du", "df", "date", "whoami", "uname",
]);
const FIND_ACTIONS = new Set(["-exec", "-execdir", "-delete", "-ok", "-okdir", "-fprint", "-fprintf", "-fls"]);
// Build and test entry points whose effects stay inside the workspace when sandboxed.
const BUILD_TEST = new Set(["make", "ninja", "ctest", "pytest", "tsc", "gcc", "g++", "gfortran", "clang", "clang++", "rustc", "javac"]);
const BUILD_TEST_SUBCOMMANDS: Record<string, Set<string>> = {
  cargo: new Set(["build", "test", "check", "clippy", "fmt", "run", "bench"]),
  go: new Set(["build", "test", "vet", "fmt", "run"]),
  fpm: new Set(["build", "test", "run"]),
  cmake: new Set(["--build", "-S", "-B"]),
  dotnet: new Set(["build", "test"]),
  mvn: new Set(["test", "compile", "verify"]),
  gradle: new Set(["test", "build"]),
};
// Tools whose first non-flag argument selects what they do; approvals are kept
// per "tool subcommand" for these and per tool otherwise.
const SUBCOMMAND_TOOLS = new Set(["git", "npm", "pnpm", "yarn", "cargo", "go", "pip", "pip3", "uv", "docker", "podman",
  "kubectl", "gh", "fpm", "dotnet", "mvn", "gradle", "brew", "apt", "conda", "poetry"]);

// A chain of plain commands: each is judged alone, and the strictest result
// wins. cd only moves inside the workspace.
export function classifyShellChain(chain: ShellChain, options: CommandPolicyOptions): CommandPolicyResult & { prefix: string } {
  const rank = (result: CommandPolicyResult) => result.decision === "deny" ? 3 : result.risky ? 2 : result.decision === "ask" ? 1 : 0;
  let worst: CommandPolicyResult & { prefix: string } = { decision: "allow", reason: "Every command in the line is allowed.", prefix: "" };
  for (const [cmd, ...args] of chain.commands) {
    const request: RunCommandRequest = { name: "run_command", cmd, args };
    const result = commandName(cmd) === "cd"
      ? (outsideWorkspacePath(args.length ? args : ["~"], options.workspaceRoot) ? risky(`cd leaves the workspace: ${args[0] ?? "~"}`) : { decision: "allow" as const, reason: "cd inside the workspace." })
      : classifyCommand(request, options);
    if (rank(result) > rank(worst)) worst = { ...result, prefix: commandPrefix(request) };
  }
  const targets = chain.redirects.filter((file) => file !== "/dev/null");
  const outside = outsideWorkspacePath(targets, options.workspaceRoot);
  if (outside && rank(worst) < 2) worst = { ...risky(`Redirection ${outside.charAt(0).toLowerCase()}${outside.slice(1)}`), prefix: worst.prefix || commandPrefix({ name: "run_command", cmd: chain.commands[0][0] }) };
  return worst;
}

export function classifyCommand(request: RunCommandRequest, options: CommandPolicyOptions): CommandPolicyResult {
  const command = commandName(request.cmd);
  const tokens = [request.cmd, ...(request.args ?? [])];
  if (!command) {
    return deny("Command is empty.");
  }
  if (tokens.some(hasShellToken)) {
    return deny("Shell operators and redirection are blocked.");
  }
  const prefix = commandPrefix(request);
  const allowed = options.allowedPrefixes?.has(prefix);
  if (DANGEROUS.has(command)) {
    return allowed ? { decision: "allow", reason: `You allowed ${prefix}.` } : risky(`${command} can delete data, change permissions or reach the network.`);
  }
  const pathError = outsideWorkspacePath(tokens, options.workspaceRoot);
  if (pathError) {
    return risky(pathError);
  }
  if (command === "powershell" || command === "pwsh") {
    return allowed ? { decision: "allow", reason: `You allowed ${prefix}.` } : risky("PowerShell runs arbitrary script code.");
  }
  const hardRule = command === "git" ? classifyGit(request.args ?? [])
    : command === "npm" ? classifyNpm(request.args ?? [], options.packageScripts)
    : undefined;
  if (hardRule?.decision === "allow") return hardRule;
  if (hardRule?.risky && !allowed) return hardRule;
  if (allowed) {
    return { decision: "allow", reason: `You allowed ${prefix}.` };
  }
  if (hardRule) return hardRule;
  if (READ_ONLY.has(command) && !(command === "rg" && (request.args ?? []).some((arg) => arg.startsWith("--pre")))) {
    return { decision: "allow", reason: `Read-only ${command}.` };
  }
  if (command === "find" && !(request.args ?? []).some((arg) => FIND_ACTIONS.has(arg))) {
    return { decision: "allow", reason: "find without actions." };
  }
  if (options.sandboxed && isBuildOrTest(command, request.args ?? [])) {
    return { decision: "allow", reason: `Build or test (${prefix}) inside the sandbox.` };
  }
  return { decision: "ask", reason: "Command is not on the auto-allow list." };
}

// The unit an approval covers: "git push", "cargo test", "python".
export function commandPrefix(request: RunCommandRequest): string {
  const command = commandName(request.cmd);
  if (!SUBCOMMAND_TOOLS.has(command)) return command;
  const sub = firstSubcommand(command, request.args ?? []);
  return sub ? `${command} ${sub}` : command;
}

// Global options that take a separate value come before the subcommand
// ("git -C dir push"); their value is not the subcommand.
const OPTIONS_WITH_VALUE: Record<string, Set<string>> = {
  git: new Set(["-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path"]),
  npm: new Set(["--prefix", "-w", "--workspace"]),
  cargo: new Set(["--manifest-path", "--config", "-Z"]),
  docker: new Set(["-H", "--host", "--context", "--config", "-c"]),
  kubectl: new Set(["-n", "--namespace", "--context", "--kubeconfig"]),
  gh: new Set(["-R", "--repo"]),
};

function firstSubcommand(command: string, args: string[]): string | undefined {
  const withValue = OPTIONS_WITH_VALUE[command];
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (!arg.startsWith("-")) return arg;
    if (withValue?.has(arg)) i++;
  }
  return undefined;
}

function isBuildOrTest(command: string, args: string[]): boolean {
  if (BUILD_TEST.has(command)) return true;
  const subcommands = BUILD_TEST_SUBCOMMANDS[command];
  if (subcommands) return args.some((arg) => subcommands.has(arg));
  if ((command === "python" || command === "python3") && args[0] === "-m") {
    return ["pytest", "unittest", "compileall", "mypy", "ruff"].includes(args[1] ?? "");
  }
  if (command === "node") return args[0] === "--test";
  if (command === "npx") return ["tsc", "vitest", "jest", "eslint", "prettier"].includes(args[0] ?? "");
  return false;
}

// The argv as a POSIX shell line, so what the user approves reads the same as
// what runs: `python3 -c 'print(1 + 1)'`, not `python3 -c print(1 + 1)`.
// In yolo mode a shell runs cmd and args joined as they are.
export function commandLine(request: RunCommandRequest, shell = false): string {
  const words = [request.cmd, ...(request.args ?? [])];
  return (shell ? words : words.map(shellQuote)).join(" ");
}

function shellQuote(word: string): string {
  if (/^[\w@%+=:,./-]+$/.test(word)) return word;
  return `'${word.replace(/'/g, "'\\''")}'`;
}

function classifyGit(args: string[]): CommandPolicyResult {
  const subcommand = firstSubcommand("git", args) ?? "";
  if (GIT_READ_ONLY.has(subcommand) || GIT_READ_ONLY_EXTRA.has(subcommand)) {
    return { decision: "allow", reason: `Read-only git ${subcommand}.` };
  }
  if (GIT_DESTRUCTIVE.has(subcommand)) {
    return risky(`git ${subcommand} can discard uncommitted work.`);
  }
  return { decision: "ask", reason: "Git command requires approval." };
}

function classifyNpm(args: string[], packageScripts: Set<string>): CommandPolicyResult {
  const [first, second] = args;
  if (PACKAGE_INSTALLS.has(first ?? "")) {
    return risky("Package installs download and run third-party code.");
  }
  if (first === "test" && packageScripts.has("test")) {
    return { decision: "allow", reason: "Declared npm test script." };
  }
  if (first === "run" && second && packageScripts.has(second)) {
    return { decision: "allow", reason: `Declared npm script: ${second}.` };
  }
  return { decision: "ask", reason: "Npm command requires approval." };
}

function outsideWorkspacePath(tokens: string[], workspaceRoot: string): string | undefined {
  for (const token of tokens.flatMap(splitPossiblePathToken)) {
    if (!looksLikePath(token)) {
      continue;
    }
    const resolved = path.isAbsolute(token) ? path.normalize(token) : path.resolve(workspaceRoot, token);
    if (!isWithin(workspaceRoot, resolved)) {
      return `Path is outside the workspace: ${token}`;
    }
  }
  return undefined;
}

function splitPossiblePathToken(token: string): string[] {
  const equals = token.indexOf("=");
  if (equals <= 0) {
    return [token];
  }
  return [token.slice(equals + 1)];
}

function looksLikePath(token: string): boolean {
  return path.isAbsolute(token) || token.startsWith(".") || token.includes("/") || token.includes("\\");
}

function hasShellToken(token: string): boolean {
  return SHELL_TOKENS.some((operator) => token.includes(operator));
}

function commandName(raw: string): string {
  const base = path.basename(raw.trim()).toLowerCase();
  return base.replace(/\.(exe|cmd|bat|ps1)$/i, "");
}

function isWithin(root: string, candidate: string): boolean {
  const relative = path.relative(path.normalize(root), candidate);
  return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
}

function deny(reason: string): CommandPolicyResult {
  return { decision: "deny", reason };
}

function risky(reason: string): CommandPolicyResult {
  return { decision: "ask", reason, risky: true };
}
