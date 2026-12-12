import * as fs from "node:fs";
import * as path from "node:path";
import { spawn, spawnSync, type ChildProcessWithoutNullStreams } from "node:child_process";

// The hackl binary: the hackl.binaryPath setting, then one on PATH that speaks
// this extension's protocol version, then the copy shipped in the VSIX.

export const PROTOCOL_VERSION = "0.9";

export function bundledBinary(extensionPath: string): string {
  return path.join(extensionPath, "bin", process.platform === "win32" ? "hackl.exe" : "hackl");
}

function versionOf(binary: string): string | undefined {
  try {
    const result = spawnSync(binary, ["--version"], { encoding: "utf8", timeout: 3000, windowsHide: true });
    return result.status === 0 ? result.stdout.trim() : undefined;
  } catch {
    return undefined;
  }
}

export function resolveBinary(extensionPath: string, configured: string | undefined): string {
  const explicit = configured?.trim();
  if (explicit) return explicit;
  const onPath = versionOf("hackl");
  if (onPath && onPath.startsWith(PROTOCOL_VERSION)) return "hackl";
  const bundled = bundledBinary(extensionPath);
  if (fs.existsSync(bundled)) {
    // A VSIX does not keep the executable bit everywhere.
    if (process.platform !== "win32") {
      try { fs.chmodSync(bundled, 0o755); } catch { /* read-only install */ }
    }
    return bundled;
  }
  return "hackl";
}

export function startHackl(binary: string, args: string[], env: NodeJS.ProcessEnv, cwd?: string): ChildProcessWithoutNullStreams {
  return spawn(binary, args, { env, cwd, stdio: ["pipe", "pipe", "pipe"], windowsHide: true });
}
