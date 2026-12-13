import * as vscode from "vscode";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import {
  ApprovalRequester,
  BackendsState,
  BasketBridge,
  ChatAnswer,
  ChatBackendsState,
  ChatState,
  PromptHandlerArgs,
} from "./chatSession";
import { ChatViewProvider } from "./chatView";
import { collectEditorContext } from "./context";
import {
  BackendChoice,
  HacklSessionRecord,
  PromptAnnotations,
  PromptMode,
  normalizeApproval,
  normalizeBackendChoice,
} from "./shared";
import { HacklAgent, type AgentEvent } from "./hackl";
import { createDebugLog, disposeDebugLog } from "./debugLog";
import {
  BasketService,
  BasketSnapshot,
  HacklTarget,
  createMarkdownSectionTarget,
  createCurrentFileTarget,
  createSourceRangeTarget,
  describeTarget,
} from "./basket";
import { HacklAnnotation, AnnotationController } from "./annotations";
import { gitTargets } from "./gitTargets";
import { handleAnnotationReply, handleDeleteAnnotationThread, handleResolveAnnotationThread } from "./annotationCommands";
import { agentSettings, readHacklConfig } from "./config";
import { resolveReviewTargets } from "./reviewTargets";
import { registerAutocomplete } from "./autocomplete";
import { deactivateEngine, onEngineStatusChange, registerEngine } from "./enginePanel";
import { clearTrustedEndpoints, isEndpointTrusted, trustEndpoint } from "./endpointTrust";
import { classifyHacklConfigurationChange } from "./configurationChange";
import { chatViewContainer, supportsSecondarySidebar } from "./viewLocation";
import { registerContextCommands } from "./contextCommands";

let statusBarItem: vscode.StatusBarItem | undefined;
let basketService: BasketService | undefined;
let annotationController: AnnotationController | undefined;
let sessionFinishedEmitter: vscode.EventEmitter<HacklSessionRecord> | undefined;
let extensionContext: vscode.ExtensionContext | undefined;
let activationDebug: ReturnType<typeof createDebugLog> | undefined;
let agent: HacklAgent | undefined;
let connectionConfigurationWriteDepth = 0;

interface ProbeResult {
  candidate: string;
  endpoint: string;
  ok: boolean;
  model?: string;
  ctx?: number;
}

// The backends as the binary sees them, with the user's pick. For a prompt
// only the backend it goes to is resolved, without probing local servers.
async function backendsState(prompt = false): Promise<BackendsState | undefined> {
  return agent?.call<BackendsState>("_hackl/backends", {
    cwd: vscode.workspace.workspaceFolders?.[0]?.uri.fsPath ?? "",
    settings: agentSettings(vscode.workspace.getConfiguration("hackl")),
    codex: readHacklConfig().codexEnabled,
    choice: readBackendChoice(),
    prompt,
  }).catch(() => undefined);
}

const API_KEY_SECRET = "hackl.apiKey";

// API keys are kept in SecretStorage, never in settings.json. Returns undefined
// when no key is stored (keyless local servers need none).
async function readApiKey(): Promise<string | undefined> {
  const value = await extensionContext?.secrets.get(API_KEY_SECRET);
  const trimmed = value?.trim();
  return trimmed ? trimmed : undefined;
}

async function promptForApiKey(): Promise<void> {
  const value = await vscode.window.showInputBox({
    title: "Hackl API Key",
    prompt: "Bearer token for the configured endpoint (e.g. OpenRouter). Stored in VS Code SecretStorage.",
    password: true,
    ignoreFocusOut: true,
  });
  if (value === undefined) return;
  const trimmed = value.trim();
  if (!trimmed) {
    await extensionContext?.secrets.delete(API_KEY_SECRET);
    vscode.window.showInformationMessage("Hackl: API key cleared.");
    return;
  }
  await extensionContext?.secrets.store(API_KEY_SECRET, trimmed);
  vscode.window.showInformationMessage("Hackl: API key saved to SecretStorage.");
}

const BACKEND_CHOICE_KEY = "hackl.backendChoice";

function readBackendChoice(): BackendChoice | undefined {
  const raw = extensionContext?.globalState.get<unknown>(BACKEND_CHOICE_KEY);
  const stored = normalizeBackendChoice(raw);
  if (stored) return stored;
  const model = readGlobalCodexModel();
  return model ? { kind: "codex", model } : undefined;
}

async function writeBackendChoice(choice: BackendChoice | undefined): Promise<void> {
  await extensionContext?.globalState.update(BACKEND_CHOICE_KEY, choice);
}

function readGlobalCodexModel(): string | undefined {
  const value = vscode.workspace.getConfiguration("hackl").inspect<string>("codex.model")?.globalValue;
  return typeof value === "string" && value.trim() ? value.trim() : undefined;
}

export interface HacklApi {
  readonly version: 1;
  getBasket(): BasketSnapshot;
  addTarget(target: HacklTarget): void;
  removeTarget(id: string): void;
  clearBasket(): void;
  onDidChangeBasket: vscode.Event<BasketSnapshot>;
  onDidFinishSession: vscode.Event<HacklSessionRecord>;
  openChat(): Thenable<void>;
}

export function activate(context: vscode.ExtensionContext): HacklApi {
  extensionContext = context;
  const useSecondarySidebar = supportsSecondarySidebar(vscode.version);
  const chatLocation = chatViewContainer(vscode.version);
  void vscode.commands.executeCommand(
    "setContext",
    "hackl.doesNotSupportSecondarySidebar",
    !useSecondarySidebar,
  );
  activationDebug = createDebugLog(readHacklConfig().debug);
  const output = vscode.window.createOutputChannel("Hackl");
  agent = new HacklAgent({
    extensionPath: context.extensionPath,
    version: String(context.extension.packageJSON?.version ?? ""),
    binaryPath: () => vscode.workspace.getConfiguration("hackl").get<string>("binaryPath"),
    apiKey: readApiKey,
    settings: () => agentSettings(vscode.workspace.getConfiguration("hackl")),
    log: (text) => output.appendLine(text),
  });
  context.subscriptions.push(output, agent, context.secrets.onDidChange((event) => {
    if (event.key === API_KEY_SECRET) agent?.restart();
  }));
  registerEngine(context, agent);
  activationDebug?.("extension.activate", {
    activationEvents: context.extension.packageJSON?.activationEvents,
    activeEditor: vscode.window.activeTextEditor?.document.uri.toString(),
    visibleEditors: vscode.window.visibleTextEditors.map((editor) => editor.document.uri.toString()),
  });
  basketService = new BasketService();
  annotationController = new AnnotationController();
  annotationController.setDebugLog(activationDebug);
  sessionFinishedEmitter = new vscode.EventEmitter<HacklSessionRecord>();
  const basketBridge = makeBasketBridge(basketService);
  const git = gitTargets((method, params) => agent ? agent.call(method, params) : Promise.reject(new Error("Hackl is not running.")));

  const chatViewProvider = new ChatViewProvider(
    context,
    answerPrompt,
    currentChatState,
    basketBridge,
    () => resolveReviewTargets(basketService!, git.staged),
    {
      history: async (root) => agent ? agent.history(root) : [],
      clear: async (root) => agent?.clear(root),
      undo: async (root) => agent ? agent.undo(root) : { ok: false, message: "Hackl is not running." },
    },
  );
  onEngineStatusChange(() => void chatViewProvider.postState());
  chatViewProvider.setBackendSetter(async (kind, model) => {
    if (kind === "codex") {
      if (!model) return;
      await writeBackendChoice({ kind: "codex", model });
      await vscode.workspace
        .getConfiguration("hackl")
        .update("codex.model", model, vscode.ConfigurationTarget.Global);
    } else {
      const cfg = readHacklConfig();
      const endpoint = cfg.endpoint || undefined;
      await writeBackendChoice({ kind: "local", model: model || "", endpoint });
      await vscode.workspace
        .getConfiguration("hackl")
        .update("model", model || "", vscode.ConfigurationTarget.Global);
    }
    await refreshStatus();
  });
  statusBarItem = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, 90);
  statusBarItem.command = "hackl.openWalkthrough";
  context.subscriptions.push(statusBarItem, basketService, annotationController, sessionFinishedEmitter);
  registerAutocomplete(context, readApiKey);

  context.subscriptions.push(
    vscode.window.registerWebviewViewProvider("hackl.chatActivitybar", chatViewProvider),
    vscode.window.registerWebviewViewProvider(ChatViewProvider.viewType, chatViewProvider),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("hackl") && !event.affectsConfiguration("hackl.autocomplete")) agent?.restart();
      if (connectionConfigurationWriteDepth > 0) return;
      const change = classifyHacklConfigurationChange(event);
      if (!change.connection) return;
      void refreshConnectionConfiguration(change, chatViewProvider);
    }),
    vscode.commands.registerCommand("hackl.chat", async () => {
      await vscode.commands.executeCommand(`workbench.view.extension.${chatLocation.container}`);
      chatViewProvider.show();
      chatViewProvider.focusInput();
    }),
    vscode.commands.registerCommand("hackl.openWalkthrough", async () => {
      await vscode.commands.executeCommand(
        "workbench.action.openWalkthrough",
        "computor-org.hackl#hackl.connect",
        false,
      );
    }),
    ...connectionCommands(chatViewProvider),
    ...registerContextCommands(basketService, annotationController, chatViewProvider, activationDebug, git),
    vscode.commands.registerCommand("hackl.reviewStagedChanges", async () => {
      await vscode.commands.executeCommand("hackl.chat");
      // The command's intent is the review itself, so submit it the way Enter
      // would instead of leaving a prefilled prompt behind.
      await chatViewProvider.submitPreset("/review", "ask", { createAnnotations: true });
    }),
  );

  void refreshStatus();

  const api: HacklApi = {
    version: 1,
    getBasket: () => basketService!.snapshot(),
    addTarget: (target) => basketService!.add(target),
    removeTarget: (id) => basketService!.remove(id),
    clearBasket: () => basketService!.clear(),
    onDidChangeBasket: basketService.onDidChange,
    onDidFinishSession: sessionFinishedEmitter.event,
    openChat: () => vscode.commands.executeCommand("hackl.chat"),
  };
  return api;
}

// Commands for the backend connection, keys, MCP servers and diagnostics.
function connectionCommands(chatViewProvider: ChatViewProvider): vscode.Disposable[] {
  return [
    vscode.commands.registerCommand("hackl.codexLogin", () => {
      const terminal = vscode.window.createTerminal({ name: "codex login" });
      terminal.show();
      terminal.sendText(`${readHacklConfig().codexCommand} login`, true);
    }),
    vscode.commands.registerCommand("hackl.selectBackend", async () => {
      await pickBackend(chatViewProvider);
    }),
    vscode.commands.registerCommand("hackl.configureConnection", async () => {
      await configurePrimaryConnection(chatViewProvider);
    }),
    vscode.commands.registerCommand("hackl.setApiKey", async () => {
      await promptForApiKey();
    }),
    vscode.commands.registerCommand("hackl.clearApiKey", async () => {
      await extensionContext?.secrets.delete(API_KEY_SECRET);
      vscode.window.showInformationMessage("Hackl: API key cleared.");
    }),
    vscode.commands.registerCommand("hackl.clearTrustedEndpoints", async () => {
      await clearTrustedEndpoints(extensionContext?.globalState);
      vscode.window.showInformationMessage("Hackl: trusted remote endpoints cleared.");
    }),
    vscode.commands.registerCommand("hackl.reconnectMcp", async () => {
      // MCP servers belong to the agent process; a new one connects them afresh.
      agent?.restart();
      vscode.window.showInformationMessage("Hackl: MCP servers reconnect with the next prompt.");
    }),
    vscode.commands.registerCommand("hackl.checkLocalServer", async () => {
      const probe = await runProbe();
      await reportProbe(probe);
      await chatViewProvider.postState();
    }),
    vscode.commands.registerCommand("hackl.refreshEndpoint", async () => {
      agent?.restart();
      const probe = await runProbe();
      await reportProbe(probe);
      await chatViewProvider.postState();
    }),
    vscode.commands.registerCommand("hackl.traceAnnotationRanges", async () => {
      activationDebug = createDebugLog(true);
      annotationController?.setDebugLog(activationDebug);
      activationDebug?.("annotations.traceCommand", {
        activeEditor: vscode.window.activeTextEditor?.document.uri.toString(),
        visibleEditors: vscode.window.visibleTextEditors.map((editor) => editor.document.uri.toString()),
        openDocuments: vscode.workspace.textDocuments.map((document) => document.uri.toString()),
      });
      annotationController?.refreshCommentingRanges();
      await vscode.commands.executeCommand("workbench.action.toggleCommenting");
      await vscode.commands.executeCommand("workbench.action.toggleCommenting");
      vscode.window.setStatusBarMessage("Hackl: refreshed annotation ranges; see Hackl Debug output.", 4000);
    }),
  ];
}

async function refreshConnectionConfiguration(
  change: ReturnType<typeof classifyHacklConfigurationChange>,
  view: ChatViewProvider,
): Promise<void> {

  const cfg = readHacklConfig();
  const stored = readBackendChoice();
  if (change.localSelection && stored?.kind === "local") {
    const state = cfg.model ? undefined : await backendsState();
    await writeBackendChoice({
      kind: "local",
      endpoint: cfg.endpoint || undefined,
      model: cfg.model || state?.local.model || stored.model,
    });
  } else if (change.codexSelection && stored?.kind === "codex") {
    const state = cfg.codexModel ? undefined : await backendsState();
    await writeBackendChoice({
      kind: "codex",
      model: cfg.codexModel || state?.codex.models[0] || stored.model,
    });
  }

  await refreshStatus();
  await view.postState();
}

function makeBasketBridge(basket: BasketService): BasketBridge {
  return {
    snapshot: () => basket.snapshot(),
    onDidChange: (listener: (snap: BasketSnapshot) => void) => basket.onDidChange(listener),
    remove: (id: string) => basket.remove(id),
    clear: () => basket.clear(),
    reveal: (id: string) => void vscode.commands.executeCommand("hackl.revealTarget", id),
  };
}

async function refreshStatus(): Promise<void> {
  if (!statusBarItem) return;
  const state = await backendsState();
  const label = (id: string) => state?.labels[id] ?? id;
  const model = state?.current.model ?? "";
  if (state?.current.kind === "codex") {
    statusBarItem.text = `$(zap) Codex · ${label(model)}`;
    statusBarItem.tooltip = `Hackl connected via codex app-server (${model})`;
  } else if (state?.local.available) {
    const chatModel = model || state.local.model || "";
    statusBarItem.text = `$(pulse) ${chatModel ? label(chatModel) : "Hackl"}`;
    statusBarItem.tooltip = `Hackl connected to ${state.local.endpoint}`;
  } else {
    statusBarItem.text = "$(plug) Hackl: connect";
    statusBarItem.tooltip = "No model detected. Click for setup help.";
  }
  statusBarItem.show();
}

async function pickBackend(view: ChatViewProvider): Promise<void> {
  const items: Array<vscode.QuickPickItem & { choice: BackendChoice }> = [];
  const state = await backendsState();
  if (state?.local.available) {
    const models = state.local.models.length ? state.local.models : [state.local.model ?? ""];
    for (const model of models) {
      items.push({
        label: `$(pulse) ${model || "Local"}`,
        description: state.local.endpoint,
        detail: "Local OpenAI-compatible server",
        choice: { kind: "local", endpoint: state.local.endpoint, model },
      });
    }
  }
  if (state?.codex.available && !state.codex.needsLogin) {
    for (const model of state.codex.models) {
      items.push({
        label: `$(zap) ${model}`,
        description: "Codex",
        detail: `codex app-server · ${state.codex.authMode === "chatgpt" ? "ChatGPT login" : "API key"}`,
        choice: { kind: "codex", model },
      });
    }
  }
  if (items.length === 0) {
    vscode.window.showInformationMessage("Hackl: no backend available. Open the setup guide to configure one.");
    return;
  }
  const picked = await vscode.window.showQuickPick(items, { title: "Hackl backend", placeHolder: "Choose backend and model" });
  if (!picked) return;
  if (picked.choice.kind === "codex") {
    await writeBackendChoice(picked.choice);
    await vscode.workspace.getConfiguration("hackl").update("codex.model", picked.choice.model, vscode.ConfigurationTarget.Global);
  } else {
    await writeBackendChoice(picked.choice);
    await vscode.workspace.getConfiguration("hackl").update("model", picked.choice.model, vscode.ConfigurationTarget.Global);
  }
  await refreshStatus();
  void view.postState();
}

async function configurePrimaryConnection(view: ChatViewProvider): Promise<void> {
  const cfg = readHacklConfig();
  const enteredEndpoint = await vscode.window.showInputBox({
    title: "Hackl: Primary endpoint",
    prompt: "Enter the llama.cpp, LM Studio, Ollama, or other OpenAI-compatible server address. /v1 is optional.",
    placeHolder: "http://localhost:8080",
    value: cfg.endpoint,
    ignoreFocusOut: true,
  });
  if (enteredEndpoint === undefined) return;

  const { endpoint } = await endpointInfo(enteredEndpoint);
  const probe = await tryProbe(endpoint, Boolean(endpoint));
  const models = probe?.ok ? await listModels(probe.endpoint, Boolean(endpoint)) : [];
  let model = cfg.model;

  if (models.length > 0) {
    const choices: Array<vscode.QuickPickItem & { model?: string; manual?: boolean }> = models.map((id) => ({
      label: id,
      description: id === cfg.model ? "current" : undefined,
      model: id,
    }));
    choices.push({ label: "$(edit) Enter model ID…", manual: true });
    const picked = await vscode.window.showQuickPick(choices, {
      title: "Hackl: Primary model",
      placeHolder: "Choose a model reported by the endpoint",
      ignoreFocusOut: true,
    });
    if (!picked) return;
    if (picked.manual) {
      const enteredModel = await promptForPrimaryModel(cfg.model);
      if (enteredModel === undefined) return;
      model = enteredModel;
    } else {
      model = picked.model ?? "";
    }
  } else {
    const enteredModel = await promptForPrimaryModel(cfg.model);
    if (enteredModel === undefined) return;
    model = enteredModel;
  }

  const settings = vscode.workspace.getConfiguration("hackl");
  connectionConfigurationWriteDepth += 1;
  try {
    await settings.update("endpoint", endpoint, vscode.ConfigurationTarget.Global);
    await settings.update("model", model, vscode.ConfigurationTarget.Global);
  } finally {
    connectionConfigurationWriteDepth -= 1;
  }
  await writeBackendChoice(model
    ? { kind: "local", endpoint: probe?.endpoint ?? (endpoint || undefined), model }
    : undefined);
  await refreshStatus();
  await view.postState();

  if (probe?.ok) {
    vscode.window.showInformationMessage(`Hackl: connected to ${probe.endpoint} (${model || probe.model || "auto model"}).`);
  } else {
    vscode.window.showInformationMessage("Hackl: connection saved. Start the server and Hackl will reconnect automatically.");
  }
}

function promptForPrimaryModel(current: string): Thenable<string | undefined> {
  return vscode.window.showInputBox({
    title: "Hackl: Primary model",
    prompt: "Enter the model ID, or leave empty to use the first model reported by the server.",
    placeHolder: "qwen",
    value: current,
    ignoreFocusOut: true,
  }).then((value) => value === undefined ? undefined : value.trim());
}

// The key belongs to the configured endpoint alone; auto-discovered local
// servers must not receive it.
async function probe(endpoint: string, endpointConfigured: boolean): Promise<ProbeResult[]> {
  const configured = endpointConfigured && endpoint;
  const params = configured ? { endpoint, apiKey: await readApiKey() } : {};
  return agent?.call<ProbeResult[]>("_hackl/servers/probe", params).catch(() => []) ?? [];
}

async function tryProbe(endpoint: string, endpointConfigured: boolean): Promise<ProbeResult | undefined> {
  return (await probe(endpoint, endpointConfigured)).find((r) => r.ok);
}

// Listing models needs the same credentials as chat: without the key an
// authenticated endpoint answers 401 and the picker shows no model.
async function listModels(endpoint: string, endpointConfigured: boolean): Promise<string[]> {
  const apiKey = endpointConfigured ? await readApiKey() : undefined;
  return (await agent?.call<string[] | null>("_hackl/servers/models", { endpoint, apiKey }).catch(() => [])) ?? [];
}

async function runProbe(): Promise<ProbeResult[]> {
  const cfg = readHacklConfig();
  return probe(cfg.endpoint, cfg.endpointConfigured);
}

async function reportProbe(probes: ProbeResult[]): Promise<void> {
  const ok = probes.find((p) => p.ok);
  if (ok) {
    const ctx = ok.ctx ? ` · ${Math.floor(ok.ctx / 1024)}k ctx` : "";
    vscode.window.showInformationMessage(`Hackl: ${ok.endpoint} ready (${ok.model ?? "model"})${ctx}.`);
  } else {
    const choice = await vscode.window.showWarningMessage(
      "Hackl: no local model server detected on the configured or default endpoints.",
      "Open walkthrough",
    );
    if (choice === "Open walkthrough") {
      await vscode.commands.executeCommand("hackl.openWalkthrough");
    }
  }
  await refreshStatus();
}

export async function deactivate(): Promise<void> {
  statusBarItem = undefined;
  basketService = undefined;
  annotationController = undefined;
  await deactivateEngine();
  agent?.dispose();
  agent = undefined;
  disposeDebugLog();
}

// The backend the binary resolved for a prompt from the user's pick.
async function promptBackend(): Promise<{ kind: "local" | "codex"; model?: string } | { error: string }> {
  const state = await backendsState(true);
  if (!state) return { error: "Hackl is not running." };
  if (state.error || !state.prompt) return { error: state.error ?? "No backend." };
  const { kind, model } = state.prompt;
  return { kind, ...(model ? { model } : {}) };
}

// Turn events the chat view shows: streamed text, phases, failed tools and the
// context meter.
function forwardEvent(event: AgentEvent, progress: PromptHandlerArgs["progress"]): void {
  if (event.type === "delta" || event.type === "phase") {
    progress?.(event);
  } else if (event.type === "tool_result" && !event.ok) {
    const target = event.args ? `${event.name} ${event.args}` : event.name;
    progress?.({ type: "phase", text: `${target} failed: ${event.reason ?? "no reason given"}` });
  } else if (event.type === "token_budget") {
    progress?.({ type: "phase", text: "Context budget updated.", inputTokens: event.inputTokens, maxContextTokens: event.maxContextTokens });
  }
}

// Shows the annotations the binary found in the answer as comment threads.
function applyAnnotations(parsed: PromptAnnotations | undefined, model: string): HacklAnnotation[] {
  if (!annotationController) return [];
  const items = (parsed?.items ?? []).map((item) => ({ ...item, authorType: "ai" as const, aiModel: model }));
  const created = annotationController.addBatch(items);
  const dropped = parsed?.dropped ?? 0;
  if (created.length > 0) {
    const dropSuffix = dropped > 0 ? ` · ${dropped} dropped` : "";
    vscode.window.setStatusBarMessage(`Hackl: ${created.length} annotation${created.length === 1 ? "" : "s"}${dropSuffix}`, 3000);
    void annotationController.focusThreadReply(created[0].id);
  } else if (!parsed || parsed.blocks === 0 || parsed.parseErrors > 0) {
    vscode.window.setStatusBarMessage("Hackl could not create annotations. Showing the raw answer.", 5000);
  } else {
    vscode.window.setStatusBarMessage("No annotations created.", 4000);
  }
  return created;
}

function emptyFolder(): string {
  const dir = path.join(os.tmpdir(), "hackl-no-folder");
  fs.mkdirSync(dir, { recursive: true });
  return dir;
}

async function answerPrompt(args: PromptHandlerArgs): Promise<ChatAnswer> {
  const { prompt, mode = "ask", progress, requestApproval, signal } = args;
  const targets: HacklTarget[] = args.targets ?? [];
  const options = args.options ?? {};
  const createAnnotations = Boolean(options.createAnnotations);
  progress?.({ type: "phase", text: "Preprocessing prompt..." });
  const cfg = readHacklConfig();
  const endpointApproval = await requireEndpointApproval(cfg.endpoint, cfg.endpointConfigured, requestApproval);
  if (endpointApproval) return endpointApproval;
  const backend = await promptBackend();
  if ("error" in backend) return { content: backend.error };
  if (!agent) return { content: "Hackl is not running." };
  // Without a folder the agent works in an empty one: it can answer over the
  // attached context but finds no files.
  const root = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath ?? emptyFolder();
  const debug = createDebugLog(cfg.debug);
  debug?.("prompt.start", { mode, backend, targets: targets.length, createAnnotations });
  const answer = await agent.prompt(root, {
    prompt,
    mode,
    editor: collectEditorContext(),
    targets,
    createAnnotations,
    images: options.images,
    backend,
    onEvent: (event) => forwardEvent(event, progress),
    requestApproval: (request) => requestApproval(request),
    signal,
  });
  debug?.("prompt.answer", answer);
  const model = answer.model ?? backend.model ?? "";
  if (answer.endpoint) progress?.({ type: "target", endpoint: answer.endpoint, model });
  const result: ChatAnswer = { prompt: answer.prompt, content: answer.content, reasoning: answer.reasoning, transcript: answer.transcript };
  const createdAnnotations = createAnnotations ? applyAnnotations(answer.annotations, model) : [];
  if (createdAnnotations.length) result.annotations = createdAnnotations;
  if (createAnnotations && !signal?.aborted) {
    emitHacklSession({
      id: answer.sessionId ?? "",
      mode,
      endpoint: answer.endpoint ?? "",
      model,
      backendKind: backend.kind,
      targets,
      answer: answer.content,
      annotations: createdAnnotations,
    });
  }
  return result;
}

// Tells API clients such as Luna about a finished review; the binary saved
// the conversation itself.
function emitHacklSession(input: Omit<HacklSessionRecord, "createdAt">): void {
  sessionFinishedEmitter?.fire({ ...input, createdAt: new Date().toISOString() });
}

// The binary's form of the endpoint and whether prompts to it leave this
// machine. Without its answer the endpoint counts as remote and needs trust.
async function endpointInfo(endpoint: string): Promise<{ endpoint: string; nonLocal: boolean }> {
  const trimmed = endpoint.trim();
  if (!trimmed) return { endpoint: "", nonLocal: false };
  const info = await agent?.call<{ endpoint: string; nonLocal: boolean }>("_hackl/endpoint", { endpoint: trimmed }).catch(() => undefined);
  return info ?? { endpoint: trimmed, nonLocal: true };
}

// A configured non-local endpoint the user has not trusted, or undefined.
async function untrustedEndpoint(endpoint: string, endpointConfigured: boolean): Promise<string | undefined> {
  if (!endpointConfigured) return undefined;
  const info = await endpointInfo(endpoint);
  return info.nonLocal && !isEndpointTrusted(extensionContext?.globalState, info.endpoint) ? info.endpoint : undefined;
}

async function requireEndpointApproval(
  endpoint: string,
  endpointConfigured: boolean,
  requestApproval?: ApprovalRequester,
): Promise<ChatAnswer | undefined> {
  const untrusted = await untrustedEndpoint(endpoint, endpointConfigured);
  if (!untrusted) return undefined;
  const { approved } = normalizeApproval(await requestApproval?.({
    title: "Trust non-local endpoint?",
    detail: `Hackl is configured to send prompts and selected context to ${untrusted}. Trust this exact endpoint for future requests?`,
    approveLabel: "Trust endpoint",
    denyLabel: "Cancel",
  }));
  if (approved) {
    await trustEndpoint(extensionContext?.globalState, untrusted);
  }
  return approved
    ? undefined
    : { content: "Request cancelled because hackl.endpoint is configured to a non-local endpoint." };
}

async function currentChatState(): Promise<ChatState> {
  const cfg = readHacklConfig();
  // The binary probes the configured endpoint even when it is non-local: a
  // /models probe sends no user content, and the send-time approval gate
  // below remains the privacy boundary.
  const backends: ChatBackendsState = await backendsState() ?? {
    local: { available: false, models: [] },
    codex: { available: false, models: [], authMode: "none", needsLogin: false },
    current: { kind: "local" },
    labels: {},
  };
  const base: ChatState = {
    type: "state",
    enableThinking: cfg.enableThinking,
    backends,
  };
  if (await untrustedEndpoint(cfg.endpoint, cfg.endpointConfigured)) {
    return { ...base, connected: false, endpoint: cfg.endpoint, endpointApprovalRequired: true };
  }
  const current = backends.current;
  if (current.kind === "codex" && backends.codex.available && !backends.codex.needsLogin) {
    return { ...base, connected: true, endpoint: "codex", model: current.model, endpointApprovalRequired: false };
  }
  if (cfg.endpointConfigured && cfg.endpoint && !backends.local.available) {
    return { ...base, endpoint: cfg.endpoint, endpointApprovalRequired: false };
  }
  return {
    ...base,
    connected: backends.local.available,
    endpoint: backends.local.endpoint,
    model: backends.local.model,
    endpointApprovalRequired: false,
  };
}
