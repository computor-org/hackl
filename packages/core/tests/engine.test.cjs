const assert = require("node:assert/strict");
const test = require("node:test");
const os = require("node:os");
const fs = require("node:fs");
const path = require("node:path");
const core = require("../dist/index.js");

const LINUX_GPU = { platform: "linux", arch: "x64", cpuCount: 16, totalRamGB: 64, freeRamGB: 40, accelerator: "cuda", vramGB: 24 };

test("parseNvidiaSmi extracts name and VRAM", () => {
  const p = core.parseNvidiaSmi("NVIDIA GeForce RTX 4090, 24576\n");
  assert.equal(p.name, "NVIDIA GeForce RTX 4090");
  assert.equal(p.vramGB, 24);
});

test("memoryBudgetGB: GPU = max(vram, half RAM); CPU leaves headroom", () => {
  assert.equal(core.memoryBudgetGB({ accelerator: "cuda", totalRamGB: 64, vramGB: 24 }), 32);
  assert.equal(core.memoryBudgetGB({ accelerator: "cpu", totalRamGB: 16 }), 13);
});

test("recommend: a ~16 GB machine prefers Qwen 9B over Gemma 12B", () => {
  assert.equal(core.recommendModel({ accelerator: "cpu", totalRamGB: 16 }).primary.alias, "qwen3.5-9b-q4");
});

test("recommend: a small machine picks a small coder model", () => {
  assert.equal(core.recommendModel({ accelerator: "cpu", totalRamGB: 8 }).primary.alias, "qwen2.5-coder-3b-q4");
});

test("recommend: a big machine picks Qwen4 35B-A3B at Q4", () => {
  assert.equal(core.recommendModel({ accelerator: "cuda", totalRamGB: 64, vramGB: 24 }).primary.alias, "qwen4-35b-a3b-q4");
});

test("recommend: a 24 GB Mac picks Qwen4 at IQ4_XS and a 32 GB Mac the Q4 build", () => {
  assert.equal(core.recommendModel({ accelerator: "metal", totalRamGB: 24 }).primary.alias, "qwen4-35b-a3b-iq4");
  assert.equal(core.recommendModel({ accelerator: "metal", totalRamGB: 32 }).primary.alias, "qwen4-35b-a3b-q4");
});

test("recommend: a larger chat-only model never displaces the largest FIM model", () => {
  // 20 GB leaves 17 GB: gpt-oss-20b (no infill tokens) fits, but autocomplete needs FIM.
  const rec = core.recommendModel({ accelerator: "cpu", totalRamGB: 20 });
  assert.equal(rec.primary.alias, "qwen3.5-9b-q4");
  assert.ok(core.findModel("gpt-oss-20b").recommendedRamGB <= rec.budgetGB);
});

test("composeServerArgs: engram models read the n-gram table lazily from mmap", () => {
  const model = core.findModel("qwen4-35b-a3b-q4");
  const knobs = core.resolveKnobs({ platform: "darwin", accelerator: "metal", totalRamGB: 32, cpuCount: 10 }, model, core.DEFAULT_ENGINE_CONFIG);
  const s = core.composeServerArgs("/m/q4.gguf", undefined, model, { ...knobs, noMmap: true }).join(" ");
  assert.match(s, /--load-mode mmap --lazy-mode on -ot per_layer_token_embd=CPU/);
  assert.doesNotMatch(s, /--load-mode none/);
});

test("composeServerArgs: noMmap maps to --load-mode none, never the removed --no-mmap", () => {
  const model = core.findModel("qwen3.5-9b-q4");
  const knobs = core.resolveKnobs({ platform: "linux", accelerator: "cpu", totalRamGB: 16, cpuCount: 8 }, model, core.DEFAULT_ENGINE_CONFIG);
  const s = core.composeServerArgs("/m/9b.gguf", undefined, model, { ...knobs, noMmap: true }).join(" ");
  assert.match(s, /--load-mode none/);
  assert.doesNotMatch(s, /--no-mmap|--lazy-mode/);
});

test("resolveKnobs: linux MoE gets CPU-MoE split, q8 KV, loopback, MTP, thread cap", () => {
  const model = { ...core.findModel("qwen3.8-27b-q4"), alias: "qwen3.8-27b-mtp-test", kind: "moe", mtp: true };
  const knobs = core.resolveKnobs({ ...LINUX_GPU, vramGB: 16 }, model, core.DEFAULT_ENGINE_CONFIG);
  assert.equal(knobs.host, "127.0.0.1");
  assert.equal(knobs.nCpuMoe, 35);
  assert.equal(knobs.cacheTypeK, "q8_0");
  assert.equal(knobs.mtp, true);
  assert.equal(knobs.threads, 14);
});

test("resolveKnobs: mtp 'off' disables spec decode even for an MTP model", () => {
  const cfg = { ...core.DEFAULT_ENGINE_CONFIG, mtp: "off" };
  const model = { ...core.findModel("qwen3.8-27b-q4"), alias: "qwen3.8-27b-mtp-test", kind: "moe", mtp: true };
  assert.equal(core.resolveKnobs(LINUX_GPU, model, cfg).mtp, false);
});

test("resolveKnobs: mac has no CPU-MoE split and no thread pinning", () => {
  const mac = { platform: "darwin", arch: "arm64", cpuCount: 10, totalRamGB: 32, freeRamGB: 20, accelerator: "metal", vramGB: 32 };
  const knobs = core.resolveKnobs(mac, core.findModel("qwen3.8-27b-q4"), core.DEFAULT_ENGINE_CONFIG);
  assert.equal(knobs.nCpuMoe, 0);
  assert.equal(knobs.threads, undefined);
  assert.equal(knobs.ubatch, undefined);
  assert.equal(knobs.cacheTypeK, "q8_0");
  assert.equal(knobs.cacheTypeV, "q8_0");
  assert.equal(knobs.flashAttn, true);
});

test("composeServerArgs: loopback, flash-attn, sampler, mmproj, n-cpu-moe, mtp", () => {
  const model = { ...core.findModel("qwen3.8-27b-q4"), alias: "qwen3.8-27b-mtp-test", kind: "moe", mtp: true };
  const knobs = core.resolveKnobs({ ...LINUX_GPU, vramGB: 16 }, model, core.DEFAULT_ENGINE_CONFIG);
  const s = core.composeServerArgs("/m/model.gguf", "/m/mmproj.gguf", model, knobs).join(" ");
  assert.match(s, /--host 127\.0\.0\.1/);
  assert.match(s, /-fa on/);
  assert.match(s, /--reasoning-format deepseek/);
  assert.match(s, /--spec-type draft-mtp/);
  assert.match(s, /--mmproj \/m\/mmproj\.gguf --mmproj-offload/);
  assert.match(s, /--n-cpu-moe 35/);
});

test("detectServer adopts a reachable server and marks it external without state", async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-state-"));
  const env = { ...process.env, XDG_STATE_HOME: dir, XDG_RUNTIME_DIR: "" };
  const fetchImpl = async (url) => {
    const u = String(url);
    if (u.includes(":8080") && u.endsWith("/models")) {
      return new Response(JSON.stringify({ data: [{ id: "qwen" }] }), { headers: { "content-type": "application/json" } });
    }
    return new Response("no", { status: 503 });
  };
  const detected = await core.detectServer(env, fetchImpl);
  assert.ok(detected, "expected a detected server");
  assert.match(detected.endpoint, /:8080/);
  assert.equal(detected.managed, false);
});

test("removeModel deletes only the managed catalog cache and clears its preference", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-model-remove-"));
  const env = {
    ...process.env,
    XDG_CONFIG_HOME: path.join(root, "config"),
    LLAMACPP_CACHE_ROOT: path.join(root, "models"),
  };
  const model = core.findModel("qwen2.5-coder-1.5b-q4");
  const dir = core.modelCacheDir(model, env);
  const outside = path.join(root, "keep.gguf");
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(path.join(dir, "weights-q4_k_m.gguf"), "weights");
  fs.writeFileSync(outside, "user-owned");
  const engine = new core.EngineManager(env);
  engine.setConfig((config) => { config.model = model.alias; });

  assert.equal(engine.removeModel(model.alias), 7);
  assert.equal(fs.existsSync(dir), false);
  assert.equal(fs.readFileSync(outside, "utf8"), "user-owned");
  assert.equal(engine.config().model, undefined);
});

test("modelPath ignores a split GGUF until every shard is on disk", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-split-"));
  const env = { ...process.env, LLAMACPP_CACHE_ROOT: root };
  const model = core.findModel("qwen4-35b-a3b-iq4");
  const dir = core.modelCacheDir(model, env);
  fs.mkdirSync(dir, { recursive: true });
  const first = path.join(dir, "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf");
  fs.writeFileSync(first, "");
  assert.equal(core.modelPath(model, env), undefined);
  fs.writeFileSync(path.join(dir, "Qwen4-35B-A3B-UD-IQ4_XS-00002-of-00002.gguf"), "");
  assert.equal(core.modelPath(model, env), first);
  fs.rmSync(root, { recursive: true });
});

test("resolveServerBin prefers the pinned managed build and flags an older one as stale", async () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-bin-"));
  const saved = { HOME: process.env.HOME, PATH: process.env.PATH };
  process.env.HOME = home;
  process.env.PATH = "";
  try {
    const env = { LLAMACPP_HOME: path.join(home, "none") };
    const exe = process.platform === "win32" ? "llama-server.exe" : "llama-server";
    const root = path.join(home, ".cache", "hackl", "llama.cpp");
    fs.mkdirSync(path.join(root, "b10488"), { recursive: true });
    fs.writeFileSync(path.join(root, "b10488", exe), "");
    const old = await core.resolveServerBin(env);
    assert.equal(old.stale, true);
    assert.match(old.bin, /b10488/);

    const flavor = "ubuntu-vulkan-x64";
    const current = core.managedInstallDir(env, flavor);
    fs.mkdirSync(current, { recursive: true });
    fs.writeFileSync(path.join(current, exe), "");
    const pinned = await core.resolveServerBin(env, flavor);
    assert.equal(pinned.stale, undefined);
    assert.equal(pinned.bin, path.join(current, exe));
    // A CUDA machine does not reuse the Vulkan build of the same tag.
    assert.equal((await core.resolveServerBin(env, "ubuntu-cuda-13.5-x64")).stale, true);

    assert.deepEqual(core.removeStaleManagedBins(env, flavor), [path.join(root, "b10488")]);
    assert.ok(fs.existsSync(path.join(current, exe)));
  } finally {
    process.env.HOME = saved.HOME;
    process.env.PATH = saved.PATH;
    fs.rmSync(home, { recursive: true, force: true });
  }
});

test("oMLX runtime: HACKL_RUNTIME overrides config.json and bad values fall back to llama.cpp", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-cfg-"));
  const env = { XDG_CONFIG_HOME: dir };
  assert.equal(core.loadEngineConfig({ ...env, HACKL_RUNTIME: "omlx" }).runtime, "omlx");
  assert.equal(core.loadEngineConfig({ ...env, HACKL_RUNTIME: "vllm" }).runtime, undefined);
  fs.rmSync(dir, { recursive: true, force: true });
});

test("oMLX runtime: recommendation only offers models with an MLX build", () => {
  const rec = core.recommendModel({ accelerator: "metal", totalRamGB: 32 }, { requireMlx: true });
  assert.ok(rec.primary.mlx);
  assert.ok(rec.alternatives.every((m) => m.mlx));
  assert.equal(core.recommendModel({ accelerator: "metal", totalRamGB: 24 }, { requireMlx: true }).primary.alias, "qwen3.5-9b-q4");
});

test("oMLX runtime: one model folder per alias, served without the Hugging Face cache", () => {
  const env = { HACKL_MLX_ROOT: "/m/mlx" };
  const model = core.findModel("qwen3.5-9b-q4");
  const knobs = core.resolveKnobs({ platform: "darwin", accelerator: "metal", totalRamGB: 16, cpuCount: 8 }, model, core.DEFAULT_ENGINE_CONFIG);
  assert.equal(core.mlxModelDir(model, env), path.join("/m/mlx", "qwen3.5-9b-q4", "qwen3.5-9b-q4"));
  assert.deepEqual(core.composeOmlxArgs(model, knobs, env),
    ["serve", "--model-dir", path.join("/m/mlx", "qwen3.5-9b-q4"), "--no-hf-cache", "--host", "127.0.0.1", "--port", "8080"]);
  assert.equal(core.omlxSupported("darwin", "arm64"), true);
  assert.equal(core.omlxSupported("linux", "x64"), false);
});

test("samplerArgs: Qwen Coder models get Qwen's coder preset without a reasoning budget", () => {
  const model = core.findModel("qwen3-coder-30b-a3b-q4");
  const knobs = core.resolveKnobs({ platform: "darwin", accelerator: "metal", totalRamGB: 32, cpuCount: 10 }, model, core.DEFAULT_ENGINE_CONFIG);
  const s = core.samplerArgs(model, knobs).join(" ");
  assert.match(s, /--temp 0\.7 --top-p 0\.8 --top-k 20/);
  assert.match(s, /--repeat-penalty 1\.05/);
  assert.doesNotMatch(s, /--reasoning-budget|--reasoning-format/);
});

test("recommend: the completion workflow makes a Coder model the single model", () => {
  const mac32 = { accelerator: "metal", totalRamGB: 32 };
  assert.equal(core.recommendModel(mac32).primary.alias, "qwen4-35b-a3b-q4");
  assert.equal(core.recommendModel(mac32, { workflow: "completion" }).primary.alias, "qwen3-coder-30b-a3b-q4");
  assert.equal(core.recommendModel({ accelerator: "metal", totalRamGB: 16 }, { workflow: "completion" }).primary.alias, "qwen2.5-coder-7b-q4");
  assert.equal(core.recommendModel(mac32, { workflow: "completion", requireMlx: true }).primary.alias, "qwen3-coder-30b-a3b-q4");
});

test("loadEngineConfig: HACKL_WORKFLOW selects the workflow and ignores unknown values", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-cfg-"));
  assert.equal(core.loadEngineConfig({ XDG_CONFIG_HOME: dir, HACKL_WORKFLOW: "completion" }).workflow, "completion");
  assert.equal(core.loadEngineConfig({ XDG_CONFIG_HOME: dir, HACKL_WORKFLOW: "chat" }).workflow, undefined);
  fs.rmSync(dir, { recursive: true, force: true });
});

test("selectModel starts an installed model instead of downloading the recommended one", async () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-sel-"));
  const env = { LLAMACPP_CACHE_ROOT: path.join(root, "cache"), XDG_CONFIG_HOME: path.join(root, "cfg") };
  const manager = new core.EngineManager(env);
  manager.probe = async () => ({ platform: "darwin", arch: "arm64", accelerator: "metal", totalRamGB: 32, cpuCount: 10 });
  assert.equal((await manager.selectModel()).alias, "qwen4-35b-a3b-q4");
  const coder = core.findModel("qwen2.5-coder-7b-q4");
  fs.mkdirSync(core.modelCacheDir(coder, env), { recursive: true });
  fs.writeFileSync(path.join(core.modelCacheDir(coder, env), "qwen2.5-coder-7b-instruct-q4_k_m.gguf"), "");
  assert.equal((await manager.selectModel()).alias, "qwen2.5-coder-7b-q4");
  assert.equal((await manager.selectModel("qwen3.5-9b-q4")).alias, "qwen3.5-9b-q4");
  fs.rmSync(root, { recursive: true, force: true });
});

test("copyReleaseFiles keeps relative library links valid after the download folder is gone", { skip: process.platform === "win32" }, () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-copy-"));
  const from = path.join(root, ".download", "llama");
  const to = path.join(root, "b1");
  fs.mkdirSync(from, { recursive: true });
  fs.mkdirSync(to);
  fs.writeFileSync(path.join(from, "libggml.so.1.2.0"), "lib");
  fs.symlinkSync("libggml.so.1.2.0", path.join(from, "libggml.so.1"));
  core.copyReleaseFiles(from, to);
  fs.rmSync(path.join(root, ".download"), { recursive: true });
  assert.equal(fs.readlinkSync(path.join(to, "libggml.so.1")), "libggml.so.1.2.0");
  assert.equal(fs.readFileSync(path.join(to, "libggml.so.1"), "utf8"), "lib");
  fs.rmSync(root, { recursive: true, force: true });
});

test("resolveKnobs: a MoE model that fits the VRAM keeps its experts on the GPU", () => {
  const coder = core.findModel("qwen3-coder-30b-a3b-q4");
  assert.equal(core.resolveKnobs({ ...LINUX_GPU, vramGB: 31.9 }, coder, core.DEFAULT_ENGINE_CONFIG).nCpuMoe, 0);
  assert.equal(core.resolveKnobs({ ...LINUX_GPU, vramGB: 15.9 }, coder, core.DEFAULT_ENGINE_CONFIG).nCpuMoe, 35);
});

test("parseNvidiaSmi adds up the VRAM of every GPU", () => {
  const p = core.parseNvidiaSmi("NVIDIA GeForce RTX 5060 Ti, 16311\nNVIDIA GeForce RTX 5060 Ti, 16311\n");
  assert.equal(p.vramGB, 31.9);
  assert.equal(p.count, 2);
  assert.equal(p.name, "2x NVIDIA GeForce RTX 5060 Ti");
});

test("releaseFlavor picks the CUDA build the NVIDIA driver supports, Vulkan otherwise", () => {
  const driver = (version) => core.parseCudaDriverVersion(`Driver Version: 590.1  CUDA Version: ${version}`);
  const linux = (version) => core.releaseFlavor({ accelerator: "cuda", cudaDriverVersion: driver(version) }, "linux", "x64");
  assert.equal(linux("13.1"), "ubuntu-cuda-13.5-x64");
  assert.equal(linux("12.9"), "ubuntu-cuda-12.8-x64");
  assert.equal(linux("12.8"), "ubuntu-cuda-12.8-x64");
  assert.equal(linux("12.2"), "ubuntu-vulkan-x64");
  assert.equal(core.releaseFlavor({ accelerator: "cpu" }, "linux", "x64"), "ubuntu-vulkan-x64");
  assert.equal(core.releaseFlavor({ accelerator: "cuda", cudaDriverVersion: driver("13.0") }, "win32", "x64"), "win-cuda-13.5-x64");
  assert.equal(core.releaseFlavor({ accelerator: "cuda", cudaDriverVersion: driver("12.6") }, "win32", "x64"), "win-cuda-12.4-x64");
  assert.equal(core.releaseFlavor({ accelerator: "cuda", cudaDriverVersion: driver("12.3") }, "win32", "x64"), "win-vulkan-x64");
  assert.equal(core.releaseFlavor({}, "darwin", "arm64"), "macos-arm64");
  for (const flavor of ["ubuntu-cuda-13.5-x64", "ubuntu-cuda-12.8-x64", "win-cuda-13.5-x64", "win-cuda-12.4-x64"]) {
    const asset = core.LLAMACPP_RELEASE.assets[flavor];
    assert.ok(asset && asset.extra.length === 1 && /^[0-9a-f]{64}$/.test(asset.extra[0].sha256), flavor);
  }
});

test("parseCudaDriverVersion reads the nvidia-smi banner", () => {
  assert.equal(core.parseCudaDriverVersion("| NVIDIA-SMI 590.48  Driver Version: 590.48  CUDA Version: 13.1  |"), 13.01);
  assert.equal(core.parseCudaDriverVersion("| NVIDIA-SMI 620.85.02   KMD Version: 620.85.02     CUDA UMD Version: 13.5     |"), 13.05);
  assert.equal(core.parseCudaDriverVersion("no gpu"), undefined);
});
