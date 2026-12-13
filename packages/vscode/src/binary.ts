import * as fs from "node:fs";
import * as path from "node:path";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";

// The hackl binary: the hackl.binaryPath setting, else the copy shipped in the
// VSIX. A hackl on PATH is ignored, since it updates on its own schedule and
// the extension must match the binary it was built with.

export function bundledBinary(extensionPath: string): string {
  return path.join(extensionPath, "bin", process.platform === "win32" ? "hackl.exe" : "hackl");
}

export function resolveBinary(extensionPath: string, configured: string | undefined): string {
  const explicit = configured?.trim();
  if (explicit) return explicit;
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
