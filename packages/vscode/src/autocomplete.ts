import * as vscode from "vscode";
import { AutocompleteConfig, readHacklConfig } from "./config";
import { resolveAutocompleteTarget } from "./autocompleteTarget";
import { FimDetectionResult, FimSupport, detectFim } from "./fimDetect";
import { requestFim } from "./fimClient";
import { completionMode, fimWindow, multiLineSetting, shapeCompletion, shapeIsFinal, stopsAtNewline, type CompletionMode } from "./fimPolicy";
import { CompletionCache, cacheContext } from "./fimCache";
import { NeighborContext } from "./fimContext";
import { shortModelLabel } from "@hackl/core";
import { ensureEngineReady } from "./enginePanel";

const STATUS_PRIORITY = 50;
const COMMAND_TOGGLE = "hackl.toggleAutocomplete";
const COMMAND_STATUS_CLICK = "hackl.autocompleteStatusClick";

type ReadyRuntime = {
  kind: "ready";
  endpoint: string;
  root: string;
  model?: string;
  apiKey?: string;
  detection: FimDetectionResult;
};

type SupportedRuntime = Omit<ReadyRuntime, "detection"> & {
  detection: FimSupport;
};

type AutocompleteRuntime =
  | ReadyRuntime
  | {
      kind: "unavailable";
      reason: string;
    };

export function registerAutocomplete(
  context: vscode.ExtensionContext,
  readApiKey: () => Promise<string | undefined>,
): void {
  const status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, STATUS_PRIORITY);
  status.command = COMMAND_STATUS_CLICK;
  status.show();
  context.subscriptions.push(status);

  new AutocompleteController(context, status, readApiKey).register();
}

class AutocompleteController {
  private resolved: AutocompleteRuntime | undefined;
  private resolving: Promise<AutocompleteRuntime | undefined> | undefined;
  private endpointDead = false;
  private pendingTimer: ReturnType<typeof setTimeout> | undefined;
  private inflight: AbortController | undefined;
  private readonly suggestions = new CompletionCache();
  private neighbors: NeighborContext | undefined;
  // Whether the model has ended a FIM answer by itself. Chat models with FIM
  // tokens (Qwen4) never do, so their blocks must end by structure early.
  private modelEnds = false;

  constructor(
    private readonly context: vscode.ExtensionContext,
    private readonly status: vscode.StatusBarItem,
    private readonly readApiKey: () => Promise<string | undefined>,
  ) {}

  register(): void {
    this.context.subscriptions.push(
      vscode.commands.registerCommand(COMMAND_TOGGLE, () => this.toggle()),
      vscode.commands.registerCommand(COMMAND_STATUS_CLICK, () => this.statusClick()),
      vscode.workspace.onDidChangeConfiguration((event) => {
        if (event.affectsConfiguration("hackl.autocomplete")
          || event.affectsConfiguration("hackl.endpoint")
          || event.affectsConfiguration("hackl.model")) {
          this.invalidate();
          void this.refresh();
        }
      }),
      this.context.secrets.onDidChange((event) => {
        if (event.key === "hackl.apiKey") {
          this.invalidate();
          void this.refresh();
        }
      }),
      vscode.languages.registerInlineCompletionItemProvider({ pattern: "**" }, this.provider()),
      this.neighbors = new NeighborContext(() => readHacklConfig().autocomplete.contextFiles),
    );
    // Keep activation lightweight; the first completion request resolves the
    // target and starts the managed engine when no external endpoint is set.
    this.updateStatus();
  }

  private async toggle(): Promise<void> {
    const cfg = vscode.workspace.getConfiguration("hackl");
    const current = cfg.get<boolean>("autocomplete.enabled", true);
    await cfg.update("autocomplete.enabled", !current, vscode.ConfigurationTarget.Global);
    if (!current) {
      void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
    }
  }

  // Status-bar click. Unlike the palette toggle, this never disables a broken
  // endpoint: clicking a warning state retries resolution instead, so a user
  // reacting to "no suggestions" does not silently turn autocomplete off.
  private async statusClick(): Promise<void> {
    const cfg = vscode.workspace.getConfiguration("hackl");
    if (!cfg.get<boolean>("autocomplete.enabled", true)) {
      await cfg.update("autocomplete.enabled", true, vscode.ConfigurationTarget.Global);
      void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
      return;
    }
    if (!isSupportedRuntime(this.resolved)) {
      this.invalidate();
      await this.refresh();
      void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
      return;
    }
    await cfg.update("autocomplete.enabled", false, vscode.ConfigurationTarget.Global);
  }

  private provider(): vscode.InlineCompletionItemProvider {
    return {
      provideInlineCompletionItems: (document, position, _context, token) => (
        this.provide(document, position, token)
      ),
    };
  }

  private async provide(
    document: vscode.TextDocument,
    position: vscode.Position,
    token: vscode.CancellationToken,
  ): Promise<vscode.InlineCompletionItem[] | undefined> {
    const cfg = readHacklConfig();
    if (!cfg.autocomplete.enabled || !shouldProvideForDocument(document, cfg.autocomplete.disabledLanguages)) return undefined;

    const runtime = await this.resolveRuntime();
    this.updateStatus(runtime);
    if (!isSupportedRuntime(runtime)) return undefined;

    this.abortPendingRequest();
    const controller = new AbortController();
    this.inflight = controller;
    const cancelSubscription = token.onCancellationRequested(() => controller.abort());

    try {
      return await this.complete(document, position, cfg.autocomplete, runtime, controller);
    } finally {
      cancelSubscription.dispose();
      this.finishRequest(controller);
    }
  }

  private async complete(
    document: vscode.TextDocument,
    position: vscode.Position,
    cfg: AutocompleteConfig,
    runtime: SupportedRuntime,
    controller: AbortController,
  ): Promise<vscode.InlineCompletionItem[] | undefined> {
    const request = requestSnapshot(document, position);
    const window = fimWindow((line) => document.lineAt(line).text, document.lineCount, position.line, position.character);
    const line = document.lineAt(position.line).text;
    const linePrefix = line.slice(0, position.character);
    const mode = completionMode(linePrefix, line.slice(position.character), multiLineSetting(cfg.multiLine));
    if (mode === "skip" || (!window.prefix.trim() && !window.suffix.trim())) return undefined;
    const context = cacheContext(window.prefix, window.suffix);
    const cached = this.suggestions.lookup(context, linePrefix);
    if (cached) return [inlineItem(cached, request.position)];
    await wait(cfg.debounceMs, controller.signal, (timer) => {
      this.pendingTimer = timer;
    });
    if (controller.signal.aborted) return undefined;
    const extra = runtime.detection.dialect === "openai-completions" ? [] : this.neighbors?.for(document) ?? [];
    const previousLine = lastNonEmptyLine(window.prefix.slice(0, window.prefix.length - linePrefix.length));
    const outcome = await fetchCompletion({ window, linePrefix, previousLine, mode, extra, patience: this.modelEnds ? 16 : 2 }, cfg, runtime, controller.signal);
    if (outcome.ended && mode === "multi") this.modelEnds = true;
    if (outcome.failed && !controller.signal.aborted) {
      this.endpointDead = true;
      this.showEndpointFailure();
    } else if (this.endpointDead) {
      this.endpointDead = false;
      this.updateStatus(runtime);
    }
    if (!outcome.text) return undefined;
    this.suggestions.remember(context, linePrefix, outcome.text);
    if (isStaleRequest(document, request)) return undefined;
    return [inlineItem(outcome.text, request.position)];
  }

  private async resolveRuntime(): Promise<AutocompleteRuntime | undefined> {
    if (this.resolved) return this.resolved;
    if (this.resolving) return this.resolving;
    this.resolving = this.detectRuntime().finally(() => {
      this.resolving = undefined;
    });
    return this.resolving;
  }

  private async detectRuntime(): Promise<AutocompleteRuntime> {
    const cfg = readHacklConfig();
    if (!cfg.endpointConfigured && !cfg.autocomplete.endpointConfigured) {
      await ensureEngineReady();
    }
    const target = await resolveAutocompleteTarget({
      chatEndpoint: cfg.endpoint,
      chatEndpointConfigured: cfg.endpointConfigured,
      chatModel: cfg.model,
      apiKey: await this.readApiKey(),
      autocomplete: cfg.autocomplete,
    });
    if (!target.available) {
      return this.cache({ kind: "unavailable", reason: target.reason });
    }
    const detection = await detectFim({ root: target.root, model: target.model, apiKey: target.apiKey });
    return this.cache({
      kind: "ready",
      endpoint: target.endpoint,
      root: target.root,
      model: target.model,
      apiKey: target.apiKey,
      detection,
    });
  }

  private cache(runtime: AutocompleteRuntime): AutocompleteRuntime {
    this.resolved = runtime;
    return runtime;
  }

  private async refresh(): Promise<void> {
    this.updateStatus();
    this.updateStatus(await this.resolveRuntime());
  }

  private updateStatus(runtime?: AutocompleteRuntime): void {
    const state = statusState(readHacklConfig().autocomplete.enabled, runtime);
    this.status.text = state.text;
    this.status.tooltip = state.tooltip;
    this.status.backgroundColor = state.warning
      ? new vscode.ThemeColor("statusBarItem.warningBackground")
      : undefined;
  }

  private showEndpointFailure(): void {
    this.status.text = "$(circle-slash) Hackl AC";
    this.status.tooltip =
      "The autocomplete endpoint answers none of /infill, /completion and /v1/completions. " +
      "Chat-only servers such as Strata need a separate FIM server in hackl.autocomplete.endpoint. Click to retry.";
    this.status.backgroundColor = new vscode.ThemeColor("statusBarItem.warningBackground");
  }

  private invalidate(): void {
    this.suggestions.clear();
    this.modelEnds = false;
    this.resolved = undefined;
    this.resolving = undefined;
    this.abortPendingRequest();
  }

  private abortPendingRequest(): void {
    this.inflight?.abort();
    this.inflight = undefined;
    if (this.pendingTimer) {
      clearTimeout(this.pendingTimer);
      this.pendingTimer = undefined;
    }
  }

  private finishRequest(controller: AbortController): void {
    if (this.inflight === controller) {
      this.inflight = undefined;
    }
    this.pendingTimer = undefined;
  }
}

interface StatusState {
  text: string;
  tooltip: string;
  warning?: boolean;
}

interface CompletionRequest {
  uri: string;
  version: number;
  position: vscode.Position;
}

function statusState(enabled: boolean, runtime?: AutocompleteRuntime): StatusState {
  if (!enabled) {
    return { text: "$(sparkle) Hackl AC", tooltip: "Inline autocomplete is off. Click to enable." };
  }
  if (!runtime) {
    return { text: "$(loading~spin) Hackl AC", tooltip: "Resolving autocomplete endpoint and FIM support..." };
  }
  if (runtime.kind === "unavailable") {
    return { text: "$(circle-slash) Hackl AC", tooltip: `${runtime.reason} Click to retry.`, warning: true };
  }
  if (!runtime.detection.supported) {
    return { text: "$(circle-slash) Hackl AC", tooltip: `${runtime.detection.reason} Click to retry.`, warning: true };
  }
  return {
    text: `$(sparkle-filled) ${runtime.model ? shortModelLabel(runtime.model) : "Hackl AC"}`,
    tooltip: `Inline autocomplete is on - ${runtime.model ?? "loaded model"} - FIM ${runtime.detection.dialect}. Click to turn off.`,
  };
}

function isSupportedRuntime(runtime?: AutocompleteRuntime): runtime is SupportedRuntime {
  return Boolean(runtime && runtime.kind === "ready" && runtime.detection.supported);
}

function shouldProvideForDocument(document: vscode.TextDocument, disabledLanguages: string[]): boolean {
  return (document.uri.scheme === "file" || document.uri.scheme === "untitled") && !disabledLanguages.includes(document.languageId);
}

function inlineItem(text: string, position: vscode.Position): vscode.InlineCompletionItem {
  return new vscode.InlineCompletionItem(text, new vscode.Range(position, position));
}

function requestSnapshot(document: vscode.TextDocument, position: vscode.Position): CompletionRequest {
  return {
    uri: document.uri.toString(),
    version: document.version,
    position: new vscode.Position(position.line, position.character),
  };
}

interface CompletionOutcome {
  text?: string;
  failed: boolean;
  ended?: boolean;
}

interface FimTurn {
  window: { prefix: string; suffix: string };
  linePrefix: string;
  previousLine: string;
  mode: Exclude<CompletionMode, "skip">;
  extra: { filename: string; text: string }[];
  patience: number;
}

async function fetchCompletion(turn: FimTurn, cfg: AutocompleteConfig, runtime: SupportedRuntime, signal: AbortSignal): Promise<CompletionOutcome> {
  const shape = { linePrefix: turn.linePrefix, previousLine: turn.previousLine, suffix: turn.window.suffix, mode: turn.mode };
  let ended = false;
  const completion = await requestFim(
    {
      root: runtime.root,
      endpoint: runtime.endpoint,
      model: runtime.model,
      apiKey: runtime.apiKey,
      support: runtime.detection,
      maxPredictMs: cfg.maxPredictMs,
    },
    {
      prefix: turn.window.prefix,
      suffix: turn.window.suffix,
      maxTokens: cfg.maxTokens,
      stopAtNewline: stopsAtNewline(turn.mode, turn.linePrefix),
      extra: turn.extra.map(({ filename, text }) => ({ filename, text })),
      isFinal: (text) => shapeIsFinal(text, shape, turn.patience),
      onEnd: (value) => { ended = value; },
      signal,
    },
  );
  if (signal.aborted) return { failed: false };
  if (completion === undefined) return { failed: true };
  const text = shapeCompletion(completion, shape, ended);
  return text.trim() ? { text, failed: false, ended } : { failed: false, ended };
}

function lastNonEmptyLine(text: string): string {
  const lines = text.split("\n");
  for (let i = lines.length - 1; i >= 0; i--) if (lines[i].trim()) return lines[i];
  return "";
}

function isStaleRequest(document: vscode.TextDocument, request: CompletionRequest): boolean {
  if (document.uri.toString() !== request.uri || document.version !== request.version) {
    return true;
  }
  const editor = vscode.window.activeTextEditor;
  return !editor
    || editor.document.uri.toString() !== request.uri
    || !editor.selection.isEmpty
    || !editor.selection.active.isEqual(request.position);
}

async function wait(
  ms: number,
  signal: AbortSignal,
  setTimerRef: (timer: ReturnType<typeof setTimeout>) => void,
): Promise<void> {
  if (ms <= 0) return;
  await new Promise<void>((resolve) => {
    const timer = setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    const onAbort = () => {
      clearTimeout(timer);
      signal.removeEventListener("abort", onAbort);
      resolve();
    };
    setTimerRef(timer);
    signal.addEventListener("abort", onAbort);
  });
}
