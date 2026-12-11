import * as os from "node:os";
import { spawn } from "node:child_process";

export type Accelerator = "cuda" | "metal" | "rocm" | "cpu";

export interface SystemProbe {
  platform: NodeJS.Platform;
  arch: string;
  cpuCount: number;
  totalRamGB: number;
  freeRamGB: number;
  accelerator: Accelerator;
  vramGB?: number;
  gpuName?: string;
  // Highest CUDA version the NVIDIA driver supports ("CUDA Version" in nvidia-smi).
  cudaDriverVersion?: number;
}

const GIB = 1024 ** 3;
function gib(bytes: number): number {
  return Math.round((bytes / GIB) * 10) / 10;
}

// Parse `nvidia-smi --query-gpu=name,memory.total --format=csv,noheader,nounits`,
// e.g. "NVIDIA GeForce RTX 4090, 24576", one line per GPU. llama.cpp splits the
// layers over all GPUs, so the usable VRAM is their sum.
export function parseNvidiaSmi(stdout: string): { vramGB: number; name: string; count: number } | undefined {
  let mib = 0;
  const names: string[] = [];
  for (const line of stdout.split(/\r?\n/).map((s) => s.trim()).filter(Boolean)) {
    const parts = line.split(",").map((s) => s.trim());
    const value = Number(parts[parts.length - 1]);
    if (parts.length < 2 || !Number.isFinite(value) || value <= 0) continue;
    mib += value;
    names.push(parts.slice(0, -1).join(", "));
  }
  if (!names.length) return undefined;
  const name = names.every((n) => n === names[0]) && names.length > 1 ? `${names.length}x ${names[0]}` : names.join(" + ");
  return { vramGB: Math.round((mib / 1024) * 10) / 10, name, count: names.length };
}

function run(cmd: string, args: string[], timeoutMs = 2500): Promise<string | undefined> {
  return new Promise((resolve) => {
    let child;
    try {
      child = spawn(cmd, args, { stdio: ["ignore", "pipe", "ignore"] });
    } catch {
      resolve(undefined);
      return;
    }
    let out = "";
    let done = false;
    const finish = (value: string | undefined): void => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      try { child?.kill(); } catch { /* ignore */ }
      resolve(value);
    };
    const timer = setTimeout(() => finish(undefined), timeoutMs);
    child.stdout?.on("data", (d) => { out += d.toString(); });
    child.on("error", () => finish(undefined));
    child.on("close", (code) => finish(code === 0 ? out : undefined));
  });
}

// True if `<bin> --version` spawns (the binary exists), regardless of exit code.
export function commandExists(bin: string): Promise<boolean> {
  return new Promise((resolve) => {
    let child;
    try {
      child = spawn(bin, ["--version"], { stdio: "ignore" });
    } catch {
      resolve(false);
      return;
    }
    let done = false;
    const finish = (v: boolean): void => { if (done) return; done = true; clearTimeout(t); try { child?.kill(); } catch { /* */ } resolve(v); };
    const t = setTimeout(() => finish(false), 2500);
    child.on("error", () => finish(false));
    child.on("close", () => finish(true));
  });
}

export async function probeSystem(): Promise<SystemProbe> {
  const base: SystemProbe = {
    platform: process.platform,
    arch: process.arch,
    cpuCount: os.cpus().length || 1,
    totalRamGB: gib(os.totalmem()),
    freeRamGB: gib(os.freemem()),
    accelerator: "cpu",
  };

  // NVIDIA (Linux/Windows/WSL).
  const smi = await run("nvidia-smi", ["--query-gpu=name,memory.total", "--format=csv,noheader,nounits"]);
  if (smi) {
    const parsed = parseNvidiaSmi(smi);
    if (parsed) {
      const cudaDriverVersion = parseCudaDriverVersion(await run("nvidia-smi", []));
      return { ...base, accelerator: "cuda", vramGB: parsed.vramGB, gpuName: parsed.name, ...(cudaDriverVersion ? { cudaDriverVersion } : {}) };
    }
  }

  // Apple Silicon: unified memory, Metal.
  if (base.platform === "darwin" && base.arch === "arm64") {
    return { ...base, accelerator: "metal", vramGB: base.totalRamGB, gpuName: "Apple Silicon (unified memory)" };
  }

  // AMD ROCm (best effort; VRAM left undetected here).
  if (await commandExists("rocm-smi")) {
    return { ...base, accelerator: "rocm" };
  }

  return base;
}

// The banner of plain `nvidia-smi` names the driver's CUDA level, e.g. "CUDA
// Version: 12.8", returned as major + minor / 100 (12.08) so 12.10 > 12.9.
export function parseCudaDriverVersion(stdout: string | undefined): number | undefined {
  const match = /CUDA (?:UMD )?Version:\s*(\d+)\.(\d+)/.exec(stdout ?? "");
  return match ? Number(match[1]) + Number(match[2]) / 100 : undefined;
}
