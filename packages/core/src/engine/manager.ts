import { probeSystem, type SystemProbe } from "./probe";
import { MODEL_CATALOG, findModel, type ModelOption } from "./catalog";
import { recommendModel, type ModelRecommendation } from "./recommend";
import { loadEngineConfig, saveEngineConfig, resolveKnobs, type EngineConfig } from "./config";
import { resolveServerBin, installManaged, releaseFlavor, type ResolvedServer } from "./install";
import { modelPath, mmprojPath, isPresent, pullModel, managedModelSize, removeManagedModel } from "./models";
import { startEngine, readEngineState, type EngineState } from "./supervisor";
import { detectServer } from "./adopt";
import { commandExists } from "./probe";
import { NODE_SANDBOX_HOST, resolveMode } from "../sandbox";
import { composeOmlxArgs, mlxModelDir, mlxPresent, omlxSupported, pullMlx, removeMlx, folderSize, mlxServeDir, resolveOmlxBin } from "./omlx";

export interface EngineStatus {
  state: "running-managed" | "running-external" | "stopped";
  endpoint?: string;
  model?: string;
  port?: number;
  pid?: number;
}

export interface ModelEntry {
  alias: string;
  present: boolean;
  hasMmproj: boolean;
  approxSizeGB: number;
  downloadGB?: number;
  sizeBytes: number;
  note?: string;
}

export interface DoctorReport {
  probe: SystemProbe;
  recommendation: ModelRecommendation;
  serverInstalled: boolean;
  serverSource?: string;
  status: EngineStatus;
  models: ModelEntry[];
  notes: string[];
}

export interface StartArgs {
  alias?: string;
  allowDownload?: boolean;
  allowRemote?: boolean;
  log?: (s: string) => void;
}

export interface EngineManagerOptions {
  serverBin?: string;
  serverArgs?: string[];
}

// Single brain for the managed/adopted local engine, shared by the CLI, the
// VS Code extension host, and the server.
export class EngineManager {
  private probed?: SystemProbe;

  constructor(
    private readonly env: NodeJS.ProcessEnv = process.env,
    private readonly options: EngineManagerOptions = {},
  ) {}

  async probe(): Promise<SystemProbe> {
    if (!this.probed) this.probed = await probeSystem();
    return this.probed;
  }

  async recommend(): Promise<ModelRecommendation> {
    return recommendModel(await this.probe(), { requireMlx: this.usesOmlx(), workflow: this.config().workflow });
  }

  config(): EngineConfig {
    return loadEngineConfig(this.env);
  }

  setConfig(mutate: (cfg: EngineConfig) => void): EngineConfig {
    return saveEngineConfig(mutate, this.env);
  }

  usesOmlx(): boolean {
    return this.config().runtime === "omlx";
  }

  listModels(): ModelEntry[] {
    const omlx = this.usesOmlx();
    return MODEL_CATALOG.filter((m) => !omlx || m.mlx).map((m) => ({
      alias: m.alias,
      present: omlx ? mlxPresent(m, this.env) : isPresent(m, this.env),
      hasMmproj: !omlx && Boolean(m.mmproj),
      approxSizeGB: m.approxSizeGB,
      downloadGB: omlx ? undefined : m.downloadGB,
      sizeBytes: omlx ? folderSize(mlxServeDir(m, this.env)) : managedModelSize(m, this.env),
      note: m.note,
    }));
  }

  removeModel(alias: string): number {
    const model = findModel(alias);
    if (!model) throw new Error(`unknown model alias: ${alias}`);
    const removed = this.usesOmlx() ? removeMlx(model, this.env) : removeManagedModel(model, this.env);
    if (this.config().model === alias) this.setConfig((cfg) => { delete cfg.model; });
    return removed;
  }

  async status(fetchImpl: typeof fetch = fetch): Promise<EngineStatus> {
    const detected = await detectServer(this.env, fetchImpl);
    if (!detected) return { state: "stopped" };
    const state = readEngineState(this.env);
    return {
      state: detected.managed ? "running-managed" : "running-external",
      endpoint: detected.endpoint,
      model: detected.model,
      port: state?.port,
      pid: detected.managed ? state?.pid : undefined,
    };
  }

  async ensureServer(log: (s: string) => void = () => {}, allowDownload = true): Promise<ResolvedServer> {
    if (this.options.serverBin) return { bin: this.options.serverBin, source: "env" };
    const flavor = releaseFlavor(await this.probe());
    const installed = await resolveServerBin(this.env, flavor);
    if (installed && !(installed.stale && allowDownload)) return installed;
    if (!allowDownload) {
      throw new Error("no llama-server found and downloading was not allowed; install llama.cpp or set LLAMACPP_HOME");
    }
    return installManaged(this.env, log, flavor);
  }

  async pull(alias: string, log?: (s: string) => void, signal?: AbortSignal): Promise<string> {
    const model = findModel(alias);
    if (!model) throw new Error(`unknown model alias: ${alias}`);
    const cfg = this.config();
    if (cfg.runtime === "omlx") return pullMlx(model, { env: this.env, log, signal });
    return pullModel(model, {
      withMmproj: cfg.mmproj !== "off" && Boolean(model.mmproj),
      env: this.env,
      log,
      signal,
    });
  }

  async selectModel(alias?: string): Promise<ModelOption> {
    const wanted = alias ?? this.config().model;
    if (wanted) {
      const model = findModel(wanted);
      if (!model) throw new Error(`unknown model alias: ${wanted}`);
      return model;
    }
    const rec = await this.recommend();
    const recommended = rec.primary;
    if (this.isInstalled(recommended)) return recommended;
    // An installed model starts at once, while the recommended one may be a long
    // download the user never asked for.
    const installed = MODEL_CATALOG.filter((m) => m.fim && m.recommendedRamGB <= rec.budgetGB
      && (!this.usesOmlx() || m.mlx) && this.isInstalled(m));
    return installed.sort((a, b) => b.recommendedRamGB - a.recommendedRamGB)[0] ?? recommended;
  }

  private isInstalled(model: ModelOption): boolean {
    return this.usesOmlx() ? mlxPresent(model, this.env) : isPresent(model, this.env);
  }

  async start(args: StartArgs = {}): Promise<EngineState> {
    const log = args.log ?? (() => {});
    const current = await this.status();
    if (current.state === "running-external") {
      throw new Error(`an external server is already running at ${current.endpoint}; hackl uses it (not managed). Stop it where it is managed, or pick another port.`);
    }
    if (current.state === "running-managed") {
      return readEngineState(this.env)!;
    }
    const model = await this.selectModel(args.alias);
    if (this.usesOmlx()) return this.startOmlx(model, args, log);
    const server = await this.ensureServer(log, args.allowDownload ?? true);
    const cfg = this.config();
    let resolvedModelPath = modelPath(model, this.env);
    const wantsMmproj = cfg.mmproj !== "off" && Boolean(model.mmproj);
    const missingMmproj = wantsMmproj && !mmprojPath(model, this.env);
    if (!resolvedModelPath || missingMmproj) {
      if (!args.allowDownload) throw new Error(`model ${model.alias} is not downloaded. Run: hackl models install ${model.alias}`);
      resolvedModelPath = await pullModel(model, { withMmproj: wantsMmproj, env: this.env, log });
    }
    const knobs = resolveKnobs(await this.probe(), model, cfg);
    if (args.allowRemote) knobs.host = "0.0.0.0";
    const mmproj = knobs.mmproj ? mmprojPath(model, this.env) : undefined;
    return startEngine({
      serverBin: server.bin,
      serverArgs: this.options.serverArgs,
      modelPath: resolvedModelPath,
      mmprojPath: mmproj,
      model,
      knobs,
      env: withLib(this.env, server.libDir),
    });
  }

  private async startOmlx(model: ModelOption, args: StartArgs, log: (s: string) => void): Promise<EngineState> {
    if (!omlxSupported()) throw new Error("the oMLX runtime needs a Mac with Apple Silicon; set runtime llama.cpp");
    if (!model.mlx) throw new Error(`${model.alias} has no MLX build; pick another model or set runtime llama.cpp`);
    const bin = await resolveOmlxBin(this.env);
    if (!bin) throw new Error("oMLX not found. Install it with: brew install jundot/omlx/omlx (or set OMLX_BIN)");
    if (!mlxPresent(model, this.env)) {
      if (!args.allowDownload) throw new Error(`model ${model.alias} is not downloaded. Run: hackl models install ${model.alias}`);
      await pullMlx(model, { env: this.env, log });
    }
    const knobs = resolveKnobs(await this.probe(), model, this.config());
    if (args.allowRemote) knobs.host = "0.0.0.0";
    // oMLX names the served model after its folder, which is the alias.
    knobs.servedAlias = model.alias;
    return startEngine({
      serverBin: bin,
      argv: composeOmlxArgs(model, knobs, this.env),
      modelPath: mlxModelDir(model, this.env),
      model,
      knobs,
      env: this.env,
    });
  }

  private async runtimeNote(): Promise<string | undefined> {
    if (!omlxSupported()) return undefined;
    const installed = Boolean(await resolveOmlxBin(this.env));
    if (this.usesOmlx()) return installed ? "Runtime: oMLX." : "Runtime: oMLX, not installed: brew install jundot/omlx/omlx";
    return installed
      ? "oMLX is installed: --runtime omlx runs MLX models, usually faster than llama.cpp on Apple Silicon."
      : "On Apple Silicon, oMLX usually decodes faster than llama.cpp: brew install jundot/omlx/omlx, then --runtime omlx.";
  }

  async doctor(fetchImpl: typeof fetch = fetch): Promise<DoctorReport> {
    const probe = await this.probe();
    const server = await resolveServerBin(this.env, releaseFlavor(probe));
    const status = await this.status(fetchImpl);
    const runtimeNote = await this.runtimeNote();
    const hfNote = (await commandExists("hf")) || (await commandExists("huggingface-cli"))
      ? undefined
      : 'Model downloads need the Hugging Face CLI: brew install huggingface-cli, or uv tool install "huggingface_hub[cli]".';
    return {
      probe,
      recommendation: recommendModel(probe, { requireMlx: this.usesOmlx(), workflow: this.config().workflow }),
      serverInstalled: Boolean(server),
      serverSource: server?.source,
      status,
      models: this.listModels(),
      notes: [
        "Qwen4 35B-A3B keeps its n-gram table on SSD: IQ4_XS fits a 24 GB Mac, Q4_K_XL a 32 GB Mac.",
        "The recommended model always ships FIM tokens, because autocomplete reuses the chat model.",
        ...(runtimeNote ? [runtimeNote] : []),
        ...(hfNote ? [hfNote] : []),
        ...(sandboxNote() ? [sandboxNote()!] : []),
      ],
    };
  }
}

function withLib(env: NodeJS.ProcessEnv, libDir?: string): NodeJS.ProcessEnv {
  if (!libDir) return env;
  const prepend = (existing?: string): string => (existing ? `${libDir}:${existing}` : libDir);
  return { ...env, LD_LIBRARY_PATH: prepend(env.LD_LIBRARY_PATH), DYLD_LIBRARY_PATH: prepend(env.DYLD_LIBRARY_PATH) };
}

// Without bubblewrap, auto mode on Linux and WSL2 leaves agent commands unconfined.
function sandboxNote(): string | undefined {
  if (process.platform !== "linux") return undefined;
  if (resolveMode({ mode: "auto" }, NODE_SANDBOX_HOST) !== "off") return undefined;
  return "Agent commands run without a sandbox: install bubblewrap (apt install bubblewrap, dnf install bubblewrap).";
}
