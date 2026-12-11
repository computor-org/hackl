import * as fs from "node:fs";
import * as path from "node:path";
import * as crypto from "node:crypto";
import { spawn } from "node:child_process";
import { llamacppHome, managedBinRoot } from "./paths";
import { commandExists } from "./probe";
import { LLAMACPP_RELEASE, type ReleaseAsset } from "./releases";

export type ServerSource = "env" | "home" | "managed" | "path";

export interface ResolvedServer {
  bin: string;
  libDir?: string;
  source: ServerSource;
  // A managed build older than the pinned tag: usable, but it may lack flags and
  // model architectures (Qwen4) that the current catalog needs.
  stale?: boolean;
}

const EXE = process.platform === "win32" ? "llama-server.exe" : "llama-server";

// Find an existing llama-server: explicit env, the slopcode-infra install dir, a
// previous managed install, then PATH. Returns undefined if none is available.
export async function resolveServerBin(env: NodeJS.ProcessEnv = process.env, flavor: string = releaseFlavor()): Promise<ResolvedServer | undefined> {
  const explicit = env.LLAMACPP_SERVER_BIN?.trim();
  if (explicit && fs.existsSync(explicit)) return { bin: explicit, libDir: path.dirname(explicit), source: "env" };

  const homeBin = path.join(llamacppHome(env), EXE);
  if (fs.existsSync(homeBin)) return { bin: homeBin, libDir: path.dirname(homeBin), source: "home" };

  const pinned = path.join(managedInstallDir(env, flavor), EXE);
  if (fs.existsSync(pinned)) return { bin: pinned, libDir: path.dirname(pinned), source: "managed" };

  if (await commandExists("llama-server")) return { bin: "llama-server", source: "path" };

  const older = newestManagedBin(env);
  if (older) return { bin: older, libDir: path.dirname(older), source: "managed", stale: true };
  return undefined;
}

// One folder per release and flavor, so switching from Vulkan to CUDA (or a new
// pin) installs next to the old build instead of reusing it.
export function managedInstallDir(env: NodeJS.ProcessEnv = process.env, flavor: string = releaseFlavor()): string {
  return path.join(managedBinRoot(env), `${LLAMACPP_RELEASE.tag}-${flavor}`);
}

// Other managed builds are superseded once the pinned one is installed.
export function removeStaleManagedBins(env: NodeJS.ProcessEnv = process.env, flavor: string = releaseFlavor()): string[] {
  const root = managedBinRoot(env);
  const keep = path.basename(managedInstallDir(env, flavor));
  const removed: string[] = [];
  let dirs: string[] = [];
  try { dirs = fs.readdirSync(root); } catch { return removed; }
  for (const dir of dirs) {
    if (dir === keep) continue;
    const full = path.join(root, dir);
    if (!fs.existsSync(path.join(full, EXE))) continue;
    fs.rmSync(full, { recursive: true, force: true });
    removed.push(full);
  }
  return removed;
}

function newestManagedBin(env: NodeJS.ProcessEnv): string | undefined {
  const root = managedBinRoot(env);
  let dirs: string[];
  try {
    dirs = fs.readdirSync(root).map((d) => path.join(root, d)).filter((d) => fs.statSync(d).isDirectory());
  } catch {
    return undefined;
  }
  for (const dir of dirs.sort().reverse()) {
    const bin = path.join(dir, EXE);
    if (fs.existsSync(bin)) return bin;
  }
  return undefined;
}

// NVIDIA machines get the CUDA build that matches the driver, including WSL2,
// where Vulkan reaches the GPU poorly. Others get Metal or Vulkan.
export function releaseFlavor(
  gpu: { accelerator?: string; cudaDriverVersion?: number } = {},
  platform: NodeJS.Platform = process.platform,
  arch: string = process.arch,
): string {
  const cpu = arch === "arm64" ? "arm64" : "x64";
  if (platform === "darwin") return `macos-${cpu}`;
  // cudaDriverVersion is major + minor / 100 (12.8 -> 12.08), see parseCudaDriverVersion.
  const cuda = gpu.accelerator === "cuda" && cpu === "x64" ? gpu.cudaDriverVersion ?? 0 : 0;
  if (platform === "win32") {
    if (cuda >= 13) return "win-cuda-13.5-x64";
    if (cuda >= 12.04) return "win-cuda-12.4-x64";
    return `win-vulkan-${cpu}`;
  }
  if (cuda >= 13) return "ubuntu-cuda-13.5-x64";
  if (cuda >= 12.08) return "ubuntu-cuda-12.8-x64";
  return `ubuntu-vulkan-${cpu}`;
}

// Download, verify (sha256), and unpack the pinned llama.cpp prebuilt for this
// platform into the managed cache. Consent is the caller's responsibility.
export async function installManaged(
  env: NodeJS.ProcessEnv = process.env,
  log: (s: string) => void = () => {},
  flavor: string = releaseFlavor(),
): Promise<ResolvedServer> {
  const table = LLAMACPP_RELEASE;
  if (!table.tag) throw new Error("no pinned llama.cpp release configured");
  const asset = table.assets[flavor];
  if (!asset) throw new Error(`no pinned llama.cpp asset for ${flavor}; install llama.cpp yourself and set LLAMACPP_HOME`);

  const destDir = managedInstallDir(env, flavor);
  const existing = path.join(destDir, EXE);
  if (fs.existsSync(existing)) return { bin: existing, libDir: destDir, source: "managed" };

  fs.mkdirSync(destDir, { recursive: true });
  const tmp = path.join(destDir, ".download");
  fs.rmSync(tmp, { recursive: true, force: true });
  try {
    const binDir = await fetchAndUnpack(asset, path.join(tmp, "main"), log);
    if (!binDir) throw new Error("llama-server not found in the downloaded archive");
    copyReleaseFiles(binDir, destDir);
    for (const extra of asset.extra ?? []) {
      const root = await fetchAndUnpack(extra, path.join(tmp, extra.name), log, true);
      if (root) copyReleaseFiles(root, destDir);
    }
  } catch (error) {
    fs.rmSync(destDir, { recursive: true, force: true });
    throw error;
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }

  if (process.platform === "darwin") {
    // ggml-org release binaries are unsigned; clear quarantine + ad-hoc sign.
    await run("xattr", ["-c", path.join(destDir, EXE)]).catch(() => {});
    await run("codesign", ["--force", "--sign", "-", path.join(destDir, EXE)]).catch(() => {});
  }
  try { fs.chmodSync(path.join(destDir, EXE), 0o755); } catch { /* */ }
  log(`installed llama.cpp ${table.tag} (${flavor}) at ${destDir}`);
  for (const dir of removeStaleManagedBins(env, flavor)) log(`removed superseded llama.cpp build ${dir}`);
  return { bin: path.join(destDir, EXE), libDir: destDir, source: "managed" };
}

// Returns the folder holding llama-server, or for a library-only archive the
// folder holding its files.
async function fetchAndUnpack(asset: ReleaseAsset, dir: string, log: (s: string) => void, libraries = false): Promise<string | undefined> {
  fs.mkdirSync(dir, { recursive: true });
  const pkg = path.join(dir, asset.name);
  log(`downloading ${asset.url}`);
  await run("curl", ["-fSL", "-o", pkg, asset.url]);
  const digest = await sha256File(pkg);
  if (digest !== asset.sha256) {
    throw new Error(`sha256 mismatch for ${asset.name}: expected ${asset.sha256}, got ${digest}`);
  }
  log(`sha256 verified: ${asset.name}`);
  const out = path.join(dir, "unpacked");
  fs.mkdirSync(out);
  if (asset.name.endsWith(".zip")) await run("unzip", ["-q", "-o", pkg, "-d", out]);
  else await run("tar", ["-xzf", pkg, "-C", out]);
  return libraries ? singleChild(out) : findBinaryDir(out);
}

function singleChild(dir: string): string {
  const entries = fs.readdirSync(dir, { withFileTypes: true });
  return entries.length === 1 && entries[0].isDirectory() ? path.join(dir, entries[0].name) : dir;
}

// Release archives link libggml.so.1 -> libggml.so.1.2.0. Resolved absolute links
// would point into the deleted download folder, and the loader would fall back to
// a system libggml with a different ABI.
export function copyReleaseFiles(fromDir: string, toDir: string): void {
  for (const entry of fs.readdirSync(fromDir)) {
    fs.cpSync(path.join(fromDir, entry), path.join(toDir, entry), { recursive: true, verbatimSymlinks: true });
  }
}

function findBinaryDir(root: string): string | undefined {
  const stack = [root];
  while (stack.length) {
    const dir = stack.pop()!;
    let entries: fs.Dirent[];
    try { entries = fs.readdirSync(dir, { withFileTypes: true }); } catch { continue; }
    for (const e of entries) {
      if (e.isDirectory()) stack.push(path.join(dir, e.name));
      else if (e.name === EXE) return dir;
    }
  }
  return undefined;
}

function sha256File(file: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const hash = crypto.createHash("sha256");
    const stream = fs.createReadStream(file);
    stream.on("data", (d) => hash.update(d));
    stream.on("end", () => resolve(hash.digest("hex")));
    stream.on("error", reject);
  });
}

function run(cmd: string, args: string[]): Promise<void> {
  return new Promise((resolve, reject) => {
    const child = spawn(cmd, args, { stdio: ["ignore", "inherit", "inherit"] });
    child.on("error", reject);
    child.on("close", (code) => (code === 0 ? resolve() : reject(new Error(`${cmd} exited ${code}`))));
  });
}
