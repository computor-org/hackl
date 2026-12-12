import * as vscode from "vscode";
import { readHacklConfig } from "./config";
import { Rpc } from "./rpc";
import { resolveBinary, startHackl } from "./binary";
import { shortModelLabel } from "./shared";

// Inline autocomplete comes from `hackl lsp`, the binary's language server:
// it keeps the documents, builds the fill-in-the-middle prompt with snippets
// of similar open files, and shapes the model's answer. This side forwards
// document changes and shows the result and a status bar item.

const STATUS_PRIORITY = 50;
const COMMAND_TOGGLE = "hackl.toggleAutocomplete";
const COMMAND_STATUS_CLICK = "hackl.autocompleteStatusClick";

export function registerAutocomplete(
  context: vscode.ExtensionContext,
  readApiKey: () => Promise<string | undefined>,
): void {
  const status = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Right, STATUS_PRIORITY);
  status.command = COMMAND_STATUS_CLICK;
  status.show();
  const controller = new AutocompleteController(context, status, readApiKey);
  context.subscriptions.push(status, controller);
  controller.register();
}

interface ServerStatus {
  state: "resolving" | "ready" | "unavailable";
  text: string;
  detail: string;
}

class AutocompleteController implements vscode.Disposable {
  private rpc?: Rpc;
  private starting?: Promise<Rpc>;
  private serverStatus?: ServerStatus;
  private readonly opened = new Set<string>();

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
        if (event.affectsConfiguration("hackl.endpoint") || event.affectsConfiguration("hackl.model")
          || event.affectsConfiguration("hackl.autocomplete.endpoint") || event.affectsConfiguration("hackl.autocomplete.model")
          || event.affectsConfiguration("hackl.binaryPath")) {
          this.restart();
        } else if (event.affectsConfiguration("hackl.autocomplete")) {
          this.rpc?.notify("workspace/didChangeConfiguration", { settings: this.settings() });
          this.updateStatus();
        }
      }),
      this.context.secrets.onDidChange((event) => {
        if (event.key === "hackl.apiKey") this.restart();
      }),
      vscode.workspace.onDidOpenTextDocument((document) => this.open(document)),
      vscode.workspace.onDidCloseTextDocument((document) => this.close(document)),
      vscode.workspace.onDidSaveTextDocument((document) => {
        if (this.opened.has(document.uri.toString())) this.rpc?.notify("textDocument/didSave", { textDocument: { uri: document.uri.toString() } });
      }),
      vscode.workspace.onDidChangeTextDocument((event) => this.change(event)),
      vscode.languages.registerInlineCompletionItemProvider({ pattern: "**" }, {
        provideInlineCompletionItems: (document, position, _context, token) => this.provide(document, position, token),
      }),
    );
    this.updateStatus();
  }

  dispose(): void {
    this.rpc?.dispose();
    this.rpc = undefined;
  }

  private settings(): Record<string, unknown> {
    const cfg = readHacklConfig().autocomplete;
    return {
      autocomplete: {
        enabled: cfg.enabled,
        multiLine: cfg.multiLine,
        maxTokens: cfg.maxTokens,
        debounceMs: cfg.debounceMs,
        maxPredictMs: cfg.maxPredictMs,
        contextFiles: cfg.contextFiles,
        disabledLanguages: cfg.disabledLanguages,
        endpoint: cfg.endpointConfigured ? cfg.endpoint : "",
        model: cfg.endpointConfigured ? cfg.model : "",
      },
    };
  }

  private restart(): void {
    this.dispose();
    this.opened.clear();
    this.serverStatus = undefined;
    this.updateStatus();
  }

  private async connection(): Promise<Rpc> {
    if (this.rpc) return this.rpc;
    this.starting ??= this.start().finally(() => { this.starting = undefined; });
    return this.starting;
  }

  private async start(): Promise<Rpc> {
    const cfg = readHacklConfig();
    const key = await this.readApiKey();
    const env: NodeJS.ProcessEnv = { ...process.env, ...(key ? { HACKL_API_KEY: key } : {}) };
    if (cfg.endpointConfigured) env.HACKL_ENDPOINT = cfg.endpoint;
    if (cfg.model) env.HACKL_MODEL = cfg.model;
    const binary = resolveBinary(this.context.extensionPath, vscode.workspace.getConfiguration("hackl").get<string>("binaryPath"));
    const root = vscode.workspace.workspaceFolders?.[0]?.uri;
    const child = startHackl(binary, ["lsp"], env, root?.fsPath);
    const rpc = new Rpc(child, "headers");
    child.on("exit", () => {
      if (this.rpc === rpc) {
        this.rpc = undefined;
        this.opened.clear();
      }
    });
    rpc.onNotification("hackl/status", (params: ServerStatus) => {
      this.serverStatus = params;
      this.updateStatus();
    });
    await rpc.request("initialize", { processId: process.pid, rootUri: root?.toString() ?? null, capabilities: {}, initializationOptions: this.settings() });
    rpc.notify("initialized", {});
    this.rpc = rpc;
    for (const document of vscode.workspace.textDocuments) this.open(document);
    return rpc;
  }

  private open(document: vscode.TextDocument): void {
    if (!this.rpc || !wanted(document)) return;
    const uri = document.uri.toString();
    this.opened.add(uri);
    this.rpc.notify("textDocument/didOpen", { textDocument: { uri, languageId: document.languageId, version: document.version, text: document.getText() } });
  }

  private close(document: vscode.TextDocument): void {
    const uri = document.uri.toString();
    if (!this.opened.delete(uri)) return;
    this.rpc?.notify("textDocument/didClose", { textDocument: { uri } });
  }

  private change(event: vscode.TextDocumentChangeEvent): void {
    const uri = event.document.uri.toString();
    if (!this.rpc || !this.opened.has(uri) || event.contentChanges.length === 0) return;
    this.rpc.notify("textDocument/didChange", {
      textDocument: { uri, version: event.document.version },
      contentChanges: event.contentChanges.map((change) => ({
        range: { start: { line: change.range.start.line, character: change.range.start.character }, end: { line: change.range.end.line, character: change.range.end.character } },
        text: change.text,
      })),
    });
  }

  private async provide(
    document: vscode.TextDocument,
    position: vscode.Position,
    token: vscode.CancellationToken,
  ): Promise<vscode.InlineCompletionItem[] | undefined> {
    const cfg = readHacklConfig().autocomplete;
    if (!cfg.enabled || !wanted(document) || cfg.disabledLanguages.includes(document.languageId)) return undefined;
    const rpc = await this.connection().catch((error) => {
      this.serverStatus = { state: "unavailable", text: "Hackl AC", detail: error instanceof Error ? error.message : String(error) };
      this.updateStatus();
      return undefined;
    });
    if (!rpc || token.isCancellationRequested) return undefined;
    if (!this.opened.has(document.uri.toString())) this.open(document);
    const controller = new AbortController();
    const subscription = token.onCancellationRequested(() => controller.abort());
    try {
      const result = await rpc.request<{ items: Array<{ insertText: string }> }>("textDocument/inlineCompletion", {
        textDocument: { uri: document.uri.toString() },
        position: { line: position.line, character: position.character },
        context: { triggerKind: 1 },
      }, controller.signal);
      if (token.isCancellationRequested || !result?.items?.length) return undefined;
      return result.items.map((item) => new vscode.InlineCompletionItem(item.insertText, new vscode.Range(position, position)));
    } catch {
      return undefined;
    } finally {
      subscription.dispose();
    }
  }

  private async toggle(): Promise<void> {
    const cfg = vscode.workspace.getConfiguration("hackl");
    const current = cfg.get<boolean>("autocomplete.enabled", true);
    await cfg.update("autocomplete.enabled", !current, vscode.ConfigurationTarget.Global);
    if (!current) void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
  }

  // Unlike the palette toggle, a click on a warning retries instead of
  // turning autocomplete off.
  private async statusClick(): Promise<void> {
    const cfg = vscode.workspace.getConfiguration("hackl");
    if (!cfg.get<boolean>("autocomplete.enabled", true)) {
      await cfg.update("autocomplete.enabled", true, vscode.ConfigurationTarget.Global);
      void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
      return;
    }
    if (this.serverStatus?.state !== "ready") {
      if (this.rpc) await this.rpc.request("hackl/reset", {}).catch(() => undefined);
      else this.restart();
      this.serverStatus = undefined;
      this.updateStatus();
      void vscode.commands.executeCommand("editor.action.inlineSuggest.trigger");
      return;
    }
    await cfg.update("autocomplete.enabled", false, vscode.ConfigurationTarget.Global);
  }

  private updateStatus(): void {
    const enabled = readHacklConfig().autocomplete.enabled;
    const server = this.serverStatus;
    this.status.backgroundColor = undefined;
    if (!enabled) {
      this.status.text = "$(sparkle) Hackl AC";
      this.status.tooltip = "Inline autocomplete is off. Click to enable.";
    } else if (!server || server.state === "resolving") {
      this.status.text = "$(loading~spin) Hackl AC";
      this.status.tooltip = "Resolving autocomplete endpoint and FIM support...";
    } else if (server.state === "unavailable") {
      this.status.text = "$(circle-slash) Hackl AC";
      this.status.tooltip = `${server.detail} Click to retry.`;
      this.status.backgroundColor = new vscode.ThemeColor("statusBarItem.warningBackground");
    } else {
      this.status.text = `$(sparkle-filled) ${server.text ? shortModelLabel(server.text) : "Hackl AC"}`;
      this.status.tooltip = `${server.detail} Click to turn off.`;
    }
  }
}

function wanted(document: vscode.TextDocument): boolean {
  return document.uri.scheme === "file" || document.uri.scheme === "untitled";
}
