import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { spawn } from "node:child_process";
import type { ModelOption } from "./catalog";
import type { Knobs } from "./config";
import { commandExists } from "./probe";

// oMLX serves every MLX model folder below --model-dir under the folder name.
// Each alias gets its own parent folder, so a managed oMLX lists exactly the one
// model Hackl started and clients that take the first listed model pick it.
export function mlxRoot(env: NodeJS.ProcessEnv = process.env): string {
  return env.HACKL_MLX_ROOT?.trim() || path.join(os.homedir(), ".cache", "hackl", "mlx");
}

export function mlxServeDir(model: ModelOption, env: NodeJS.ProcessEnv = process.env): string {
  return path.join(mlxRoot(env), model.alias);
}

export function mlxModelDir(model: ModelOption, env: NodeJS.ProcessEnv = process.env): string {
  return path.join(mlxServeDir(model, env), model.alias);
}

export function mlxPresent(model: ModelOption, env: NodeJS.ProcessEnv = process.env): boolean {
  return fs.existsSync(path.join(mlxModelDir(model, env), "config.json"));
}

export function omlxSupported(platform: NodeJS.Platform = process.platform, arch: string = process.arch): boolean {
  return platform === "darwin" && arch === "arm64";
}

// Homebrew (`brew install jundot/omlx/omlx`) and the macOS app both put `omlx` on PATH.
export async function resolveOmlxBin(env: NodeJS.ProcessEnv = process.env): Promise<string | undefined> {
  const explicit = env.OMLX_BIN?.trim();
  if (explicit && fs.existsSync(explicit)) return explicit;
  return (await commandExists("omlx")) ? "omlx" : undefined;
}

export function composeOmlxArgs(model: ModelOption, knobs: Knobs, env: NodeJS.ProcessEnv = process.env): string[] {
  return [
    "serve",
    "--model-dir", mlxServeDir(model, env),
    // Without this oMLX also lists every MLX model in the Hugging Face cache.
    "--no-hf-cache",
    "--host", knobs.host,
    "--port", String(knobs.port),
  ];
}

export async function pullMlx(
  model: ModelOption,
  opts: { env?: NodeJS.ProcessEnv; log?: (s: string) => void; signal?: AbortSignal } = {},
): Promise<string> {
  const env = opts.env ?? process.env;
  if (!model.mlx) throw new Error(`${model.alias} has no MLX build; use the llama.cpp runtime`);
  const dir = mlxModelDir(model, env);
  if (mlxPresent(model, env)) return dir;
  const cli = (await commandExists("hf")) ? "hf" : (await commandExists("huggingface-cli")) ? "huggingface-cli" : undefined;
  if (!cli) throw new Error('Hugging Face CLI not found. Install with: uv tool install "huggingface_hub[cli]"');
  opts.log?.(`downloading ${model.alias} (MLX) from ${model.mlx} (license: ${model.license})`);
  await new Promise<void>((resolve, reject) => {
    const child = spawn(cli, ["download", model.mlx!, "--local-dir", dir], { stdio: ["ignore", "pipe", "pipe"] });
    const forward = (chunk: Buffer): void => {
      for (const line of chunk.toString("utf8").split(/\r?\n/)) if (line.trim()) opts.log?.(line);
    };
    child.stdout.on("data", forward);
    child.stderr.on("data", forward);
    const cancel = (): void => { child.kill(); };
    opts.signal?.addEventListener("abort", cancel, { once: true });
    child.on("error", reject);
    child.on("close", (code) => {
      opts.signal?.removeEventListener("abort", cancel);
      if (opts.signal?.aborted) reject(new Error("download cancelled"));
      else if (code === 0) resolve();
      else reject(new Error(`${cli} exited ${code}`));
    });
  });
  if (!mlxPresent(model, env)) throw new Error(`download finished but ${dir} has no config.json`);
  return dir;
}

export function removeMlx(model: ModelOption, env: NodeJS.ProcessEnv = process.env): number {
  const dir = mlxServeDir(model, env);
  const size = folderSize(dir);
  fs.rmSync(dir, { recursive: true, force: true });
  return size;
}

export function folderSize(dir: string): number {
  let total = 0;
  const stack = [dir];
  while (stack.length) {
    const d = stack.pop()!;
    let entries: fs.Dirent[];
    try { entries = fs.readdirSync(d, { withFileTypes: true }); } catch { continue; }
    for (const e of entries) {
      const full = path.join(d, e.name);
      if (e.isDirectory()) stack.push(full);
      else try { total += fs.statSync(full).size; } catch { /* vanished */ }
    }
  }
  return total;
}
