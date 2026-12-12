import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { configPath } from "./engine/paths";
import { readJsonFile } from "./jsonStore";

// Isolation for run_command. Reads stay unrestricted so compilers, interpreters
// and caches keep working; writes are limited to the workspace, the temp
// directories and configured extra paths; the network can be switched off.
// "wrapper" prefixes every command with a configured argv instead, for an
// existing container (Incus, Apple container) or WSL2 from Windows.

export type SandboxMode = "off" | "auto" | "bwrap" | "seatbelt" | "wrapper";

export interface SandboxConfig {
  mode: SandboxMode;
  // argv prefix for "wrapper"; "{cwd}" is replaced by the workspace root.
  wrapper?: string[];
  network?: boolean;
  writable?: string[];
}

export const DEFAULT_SANDBOX: SandboxConfig = { mode: "auto", network: true };

export interface SandboxHost {
  platform: NodeJS.Platform;
  tmpdir: string;
  homedir: string;
  exists(file: string): boolean;
  isDirectory?(file: string): boolean;
}

export const NODE_SANDBOX_HOST: SandboxHost = {
  platform: process.platform,
  tmpdir: os.tmpdir(),
  homedir: os.homedir(),
  exists: (file) => fs.existsSync(file),
  isDirectory: (file) => { try { return fs.statSync(file).isDirectory(); } catch { return false; } },
};

// Credentials a sandboxed command never reads. Reads stay open otherwise, and
// with the network on, a build script the model wrote could send these out.
const SECRET_PATHS = [
  ".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".netrc", ".git-credentials", ".npmrc", ".pypirc",
  ".config/gh", ".config/gcloud", ".config/hackl",
];
// Workspace paths a sandboxed command never writes: git hooks and config run
// later outside the sandbox, and editor and Hackl settings change what runs.
const PROTECTED_PATHS = [".git/hooks", ".git/config", ".hackl", ".vscode"];

export interface SandboxLimits {
  hidden: { path: string; directory: boolean }[];
  readOnly: string[];
}

export function sandboxLimits(cwd: string, host: SandboxHost): SandboxLimits {
  const isDirectory = host.isDirectory ?? (() => true);
  const hidden = SECRET_PATHS.map((entry) => path.join(host.homedir, entry))
    .filter((file) => host.exists(file))
    .map((file) => ({ path: file, directory: isDirectory(file) }));
  const readOnly = PROTECTED_PATHS.map((entry) => path.join(cwd, entry)).filter((file) => host.exists(file));
  return { hidden, readOnly };
}

export interface SandboxedCommand {
  command: string;
  args: string[];
  shell: boolean;
  // What isolation applies, for the tool result and the audit line.
  label: string;
}

const BWRAP_CANDIDATES = ["/usr/bin/bwrap", "/bin/bwrap", "/usr/local/bin/bwrap"];
const SANDBOX_EXEC = "/usr/bin/sandbox-exec";

// shell: the caller wants a shell command line (Yolo), passed as `command`.
export function sandboxCommand(
  command: string,
  args: string[],
  shell: boolean,
  cwd: string,
  config: SandboxConfig = DEFAULT_SANDBOX,
  host: SandboxHost = NODE_SANDBOX_HOST,
): SandboxedCommand {
  const mode = resolveMode(config, host);
  if (mode === "off") {
    return { command, args, shell, label: "no sandbox" };
  }
  // A shell gets command and args joined, as Node's spawn with shell: true does.
  const argv = shell ? posixShell([command, ...args].join(" ")) : [command, ...args];
  if (mode === "wrapper") {
    const prefix = (config.wrapper ?? []).map((part) => part.split("{cwd}").join(cwd));
    if (!prefix.length) throw new Error("sandbox mode wrapper needs a wrapper command");
    return { command: prefix[0], args: [...prefix.slice(1), ...argv], shell: false, label: `wrapper ${prefix[0]}` };
  }
  const writable = writablePaths(cwd, config, host);
  const limits = sandboxLimits(cwd, host);
  if (mode === "bwrap") {
    const bwrap = BWRAP_CANDIDATES.find((file) => host.exists(file)) ?? "bwrap";
    return { command: bwrap, args: [...bwrapArgs(cwd, writable, config.network !== false, limits), ...argv], shell: false, label: "bwrap" };
  }
  const profile = seatbeltProfile(writable, config.network !== false, limits);
  return { command: SANDBOX_EXEC, args: ["-p", profile, ...argv], shell: false, label: "seatbelt" };
}

export function resolveMode(config: SandboxConfig, host: SandboxHost): Exclude<SandboxMode, "auto"> {
  if (config.mode !== "auto") return config.mode;
  if (config.wrapper?.length) return "wrapper";
  if (host.platform === "linux" && BWRAP_CANDIDATES.some((file) => host.exists(file))) return "bwrap";
  if (host.platform === "darwin" && host.exists(SANDBOX_EXEC)) return "seatbelt";
  return "off";
}

function posixShell(commandLine: string): string[] {
  return ["/bin/sh", "-c", commandLine];
}

function writablePaths(cwd: string, config: SandboxConfig, host: SandboxHost): string[] {
  const paths = [cwd, host.tmpdir, "/tmp", ...(config.writable ?? [])]
    .map((entry) => entry.startsWith("~/") ? path.join(host.homedir, entry.slice(2)) : entry)
    .filter((entry) => path.isAbsolute(entry) && host.exists(entry));
  return [...new Set(paths)];
}

// The root is bound read-only and the writable paths again on top, at their real
// absolute paths and under the same uid, so file ownership and paths in compiler
// output match the host.
export function bwrapArgs(cwd: string, writable: string[], network: boolean, limits: SandboxLimits = NO_LIMITS): string[] {
  const args = ["--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc"];
  for (const dir of writable) args.push("--bind", dir, dir);
  // After the writable binds, so these win inside the workspace.
  for (const file of limits.readOnly) args.push("--ro-bind", file, file);
  for (const entry of limits.hidden) args.push(...(entry.directory ? ["--tmpfs", entry.path] : ["--ro-bind", "/dev/null", entry.path]));
  if (!network) args.push("--unshare-net");
  args.push("--die-with-parent", "--chdir", cwd, "--");
  return args;
}

// Seatbelt applies the last matching rule, so the write grants follow the
// blanket write denial.
const NO_LIMITS: SandboxLimits = { hidden: [], readOnly: [] };

export function seatbeltProfile(writable: string[], network: boolean, limits: SandboxLimits = NO_LIMITS): string {
  const lines = [
    "(version 1)",
    "(allow default)",
    "(deny file-write* (subpath \"/\"))",
    "(allow file-write* (literal \"/dev/null\") (literal \"/dev/stdout\") (literal \"/dev/stderr\") (regex #\"^/dev/tty\") (regex #\"^/dev/fd/\"))",
  ];
  for (const dir of writable) {
    for (const variant of macosAliases(dir)) lines.push(`(allow file-write* (subpath ${sbplString(variant)}))`);
  }
  for (const file of limits.readOnly) {
    for (const variant of macosAliases(file)) lines.push(`(deny file-write* (subpath ${sbplString(variant)}))`);
  }
  for (const entry of limits.hidden) {
    for (const variant of macosAliases(entry.path)) lines.push(`(deny file-read* file-write* (${entry.directory ? "subpath" : "literal"} ${sbplString(variant)}))`);
  }
  if (!network) {
    lines.push("(deny network*)");
    lines.push("(allow network* (remote unix-socket))");
    // Only the remote side: a (local ip ...) filter also matched outbound
    // connections to the internet on macOS 26.
    lines.push("(allow network-outbound (remote ip \"localhost:*\"))");
  }
  return lines.join("\n");
}

// /tmp and /var are symlinks into /private on macOS; Seatbelt matches the
// resolved path.
function macosAliases(dir: string): string[] {
  const variants = [dir];
  for (const prefix of ["/tmp", "/var", "/etc"]) {
    if (dir === prefix || dir.startsWith(`${prefix}/`)) variants.push(`/private${dir}`);
  }
  return variants;
}

function sbplString(value: string): string {
  return `"${value.replace(/\\/g, "\\\\").replace(/"/g, "\\\"")}"`;
}

const MODES: SandboxMode[] = ["off", "auto", "bwrap", "seatbelt", "wrapper"];

// Validates a "sandbox" block from the user's global config. Unknown or
// malformed fields fall back to the defaults instead of weakening isolation.
export function parseSandboxConfig(value: unknown, base: SandboxConfig = DEFAULT_SANDBOX): SandboxConfig {
  if (!value || typeof value !== "object") return { ...base };
  const raw = value as Record<string, unknown>;
  const out: SandboxConfig = { ...base };
  if (typeof raw.mode === "string" && (MODES as string[]).includes(raw.mode)) out.mode = raw.mode as SandboxMode;
  if (typeof raw.network === "boolean") out.network = raw.network;
  if (isStringList(raw.wrapper) && raw.wrapper.length) out.wrapper = raw.wrapper;
  if (isStringList(raw.writable)) out.writable = raw.writable;
  return out;
}

// HACKL_SANDBOX=off|auto|bwrap|seatbelt|wrapper, HACKL_SANDBOX_NETWORK=0|1,
// HACKL_SANDBOX_WRAPPER='["wsl.exe","--cd","{cwd}","-e"]'.
export function sandboxFromEnv(env: NodeJS.ProcessEnv, base: SandboxConfig = DEFAULT_SANDBOX): SandboxConfig {
  const out = { ...base };
  const mode = env.HACKL_SANDBOX?.trim();
  if (mode && (MODES as string[]).includes(mode)) out.mode = mode as SandboxMode;
  const network = env.HACKL_SANDBOX_NETWORK?.trim();
  if (network === "0" || network === "false") out.network = false;
  if (network === "1" || network === "true") out.network = true;
  const wrapper = env.HACKL_SANDBOX_WRAPPER?.trim();
  if (wrapper) {
    try {
      const parsed: unknown = JSON.parse(wrapper);
      if (isStringList(parsed) && parsed.length) out.wrapper = parsed;
    } catch { /* keep the previous wrapper */ }
  }
  return out;
}

function isStringList(value: unknown): value is string[] {
  return Array.isArray(value) && value.every((item) => typeof item === "string" && item.length > 0);
}

// The user's global config (~/.config/hackl/config.json) plus the environment.
// Frontends without their own settings store (server, desktop) use this.
export function loadSandboxConfig(env: NodeJS.ProcessEnv = process.env): SandboxConfig {
  const file = readJsonFile<{ sandbox?: unknown }>(configPath(env));
  return sandboxFromEnv(env, parseSandboxConfig(file?.sandbox));
}
