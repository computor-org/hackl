import * as vscode from "vscode";
import * as fs from "node:fs";
import { Rpc } from "./rpc";
import { resolveBinary, startHackl } from "./binary";
import { errorKeys, newErrorsReport } from "./editDiagnostics";
import type { ContextDocument } from "./context";
import type { ApprovalAnswer, ApprovalScope, ConversationMessage, HacklTarget, PromptAnnotations, PromptMode } from "./shared";

// The agent runs in the hackl binary, spoken to over the Agent Client
// Protocol. This module keeps one `hackl acp` process per window and one ACP
// session per workspace folder, and lets the agent read and write files
// through VS Code, so it sees unsaved changes and edits land in the undo stack.

export interface ApprovalPrompt {
  title: string;
  detail: string;
  approveLabel: string;
  denyLabel: string;
  prefix?: string;
  risky?: boolean;
  scopes?: ApprovalScope[];
}

export type AgentEvent =
  | { type: "phase"; text: string }
  | { type: "token_budget"; inputTokens: number; maxContextTokens: number }
  | { type: "delta"; channel: "answer" | "reasoning"; text: string }
  | { type: "tool_result"; name: string; args: string; ok: boolean; reason?: string };

export interface PromptRequest {
  prompt: string;
  mode: PromptMode;
  editor: ContextDocument[];
  targets: HacklTarget[];
  createAnnotations: boolean;
  images?: string[];
  backend?: { kind: "local" | "codex"; model?: string };
  onEvent: (event: AgentEvent) => void;
  requestApproval: (prompt: ApprovalPrompt) => Promise<ApprovalAnswer>;
  signal?: AbortSignal;
}

export interface PromptResult {
  // The prompt as the binary sent it, /review expanded.
  prompt?: string;
  // The binary's saved session the turn belongs to.
  sessionId?: string;
  content: string;
  reasoning?: string;
  transcript?: ConversationMessage[];
  model?: string;
  endpoint?: string;
  annotations?: PromptAnnotations;
}

interface Turn {
  request: PromptRequest;
  calls: Map<string, { name: string; args: string }>;
}

export interface AgentOptions {
  extensionPath: string;
  version: string;
  binaryPath: () => string | undefined;
  apiKey: () => Promise<string | undefined>;
  // Editor settings that override ~/.config/hackl/config.json.
  settings: () => Record<string, unknown>;
  log: (text: string) => void;
}

export class HacklAgent implements vscode.Disposable {
  private rpc?: Rpc;
  private starting?: Promise<Rpc>;
  private readonly sessions = new Map<string, Promise<string>>();
  // The last session of each folder, which outlives a restart of the binary.
  private readonly conversations = new Map<string, string>();
  private readonly turns = new Map<string, Turn>();
  private readonly engineLog = new vscode.EventEmitter<string>();
  readonly onEngineLog = this.engineLog.event;

  constructor(private readonly options: AgentOptions) {}

  dispose(): void {
    this.rpc?.dispose();
    this.rpc = undefined;
    this.sessions.clear();
  }

  // Settings or the API key changed: the next request starts afresh.
  restart(): void {
    this.dispose();
  }

  private async connection(): Promise<Rpc> {
    if (this.rpc) return this.rpc;
    this.starting ??= this.start().finally(() => { this.starting = undefined; });
    return this.starting;
  }

  private async start(): Promise<Rpc> {
    const binary = resolveBinary(this.options.extensionPath, this.options.binaryPath());
    const key = await this.options.apiKey();
    const env = { ...process.env, ...(key ? { HACKL_API_KEY: key } : {}) };
    const child = startHackl(binary, ["acp"], env);
    child.stderr.on("data", (chunk: Buffer) => this.options.log(chunk.toString("utf8").trimEnd()));
    const rpc = new Rpc(child, "lines");
    child.on("exit", () => {
      if (this.rpc === rpc) {
        this.rpc = undefined;
        this.sessions.clear();
      }
    });
    rpc.onNotification("session/update", (params) => this.update(params));
    rpc.onNotification("_hackl/event", (params) => this.event(params));
    rpc.onNotification("_hackl/engine/log", (params) => this.engineLog.fire(String(params?.text ?? "")));
    rpc.onRequest("session/request_permission", (params) => this.permission(params));
    rpc.onRequest("fs/read_text_file", (params) => readTextFile(params.path));
    rpc.onRequest("fs/write_text_file", (params) => writeTextFile(params.path, params.content));
    await rpc.request("initialize", {
      protocolVersion: 1,
      clientCapabilities: { fs: { readTextFile: true, writeTextFile: true }, terminal: false },
      clientInfo: { name: "hackl-vscode", version: this.options.version },
    });
    this.rpc = rpc;
    return rpc;
  }

  private async session(cwd: string, backend?: PromptRequest["backend"]): Promise<string> {
    const rpc = await this.connection();
    let id = this.sessions.get(cwd);
    if (!id) {
      id = this.open(rpc, cwd, backend);
      this.sessions.set(cwd, id);
      id.then((sessionId) => this.conversations.set(cwd, sessionId), () => this.sessions.delete(cwd));
    }
    return id;
  }

  // Continues the folder's conversation when the binary saved it, else
  // starts a new one.
  private async open(rpc: Rpc, cwd: string, backend?: PromptRequest["backend"]): Promise<string> {
    const params = { cwd, mcpServers: [], _meta: { hackl: { settings: this.options.settings(), backend } } };
    const previous = this.conversations.get(cwd);
    if (previous) {
      const loaded = await rpc.request("session/load", { ...params, sessionId: previous }).then(() => true, () => false);
      if (loaded) return previous;
    }
    return (await rpc.request<{ sessionId: string }>("session/new", params)).sessionId;
  }

  // The folder's conversation as the chat view shows it.
  async history(cwd: string): Promise<ConversationMessage[]> {
    if (!this.sessions.has(cwd) && !this.conversations.has(cwd)) return [];
    const sessionId = await this.session(cwd);
    return (await this.call<{ history: ConversationMessage[] | null }>("_hackl/history", { sessionId })).history ?? [];
  }

  // Ends the folder's conversation; the next prompt starts a new one.
  async clear(cwd: string): Promise<void> {
    const id = this.sessions.get(cwd);
    this.sessions.delete(cwd);
    this.conversations.delete(cwd);
    const sessionId = await id?.catch(() => undefined);
    if (sessionId && this.rpc) await this.rpc.request("_hackl/close", { sessionId }).catch(() => undefined);
  }

  async prompt(cwd: string, request: PromptRequest): Promise<PromptResult> {
    const rpc = await this.connection();
    const sessionId = await this.session(cwd, request.backend);
    const turn: Turn = { request, calls: new Map() };
    this.turns.set(sessionId, turn);
    const cancel = (): void => rpc.notify("session/cancel", { sessionId });
    request.signal?.addEventListener("abort", cancel, { once: true });
    try {
      const blocks: unknown[] = [{ type: "text", text: request.prompt }];
      for (const url of request.images ?? []) {
        const match = /^data:(image\/[\w+.-]+);base64,(.*)$/.exec(url);
        if (match) blocks.push({ type: "image", mimeType: match[1], data: match[2] });
      }
      const result = await rpc.request<{ stopReason: string; _meta?: { hackl?: PromptResult } }>("session/prompt", {
        sessionId,
        prompt: blocks,
        _meta: {
          hackl: {
            mode: request.mode,
            editor: request.editor,
            targets: request.targets,
            createAnnotations: request.createAnnotations,
            backend: request.backend,
          },
        },
      });
      if (result.stopReason === "cancelled") {
        const error = new Error("Cancelled");
        error.name = "AbortError";
        throw error;
      }
      return result._meta?.hackl ?? { content: "" };
    } finally {
      request.signal?.removeEventListener("abort", cancel);
      this.turns.delete(sessionId);
    }
  }

  // A Hackl method beyond ACP: engine, servers, Codex, undo.
  async call<T = any>(method: string, params: Record<string, unknown> = {}, signal?: AbortSignal): Promise<T> {
    return (await this.connection()).request<T>(method, params, signal);
  }

  async undo(cwd: string): Promise<{ ok: boolean; message: string }> {
    const sessionId = await this.session(cwd);
    return this.call("_hackl/undo", { sessionId });
  }

  private update(params: any): void {
    const turn = this.turns.get(params?.sessionId);
    const update = params?.update;
    if (!turn || !update) return;
    const emit = turn.request.onEvent;
    switch (update.sessionUpdate) {
      case "agent_message_chunk":
        emit({ type: "delta", channel: "answer", text: update.content?.text ?? "" });
        return;
      case "agent_thought_chunk":
        emit({ type: "delta", channel: "reasoning", text: update.content?.text ?? "" });
        return;
      case "tool_call": {
        const title = String(update.title ?? update.name ?? "tool");
        const name = String(update.name ?? title.split(" ")[0]);
        turn.calls.set(update.toolCallId, { name, args: title.slice(name.length).trim() });
        emit({ type: "phase", text: `Running tool: ${title}` });
        return;
      }
      case "tool_call_update": {
        if (update.status !== "failed") return;
        const call = turn.calls.get(update.toolCallId) ?? { name: "tool", args: "" };
        const text = String(update.content?.[0]?.content?.text ?? "");
        const reason = text.split("\n").map((line) => line.trim()).find(Boolean) ?? "the tool returned no reason";
        emit({ type: "tool_result", name: call.name, args: call.args, ok: false, reason: reason.length > 120 ? `${reason.slice(0, 117)}...` : reason });
        return;
      }
    }
  }

  private event(params: any): void {
    const turn = this.turns.get(params?.sessionId);
    const event = params?.event;
    if (!turn || !event) return;
    if (event.type === "phase") turn.request.onEvent({ type: "phase", text: event.text });
    if (event.type === "token_budget") turn.request.onEvent({ type: "token_budget", inputTokens: event.inputTokens, maxContextTokens: event.maxContextTokens });
  }

  // The binary sends the request itself in _meta.hackl; the options are the
  // ACP form of the same choices.
  private async permission(params: any): Promise<unknown> {
    const turn = this.turns.get(params?.sessionId);
    const options: Array<{ optionId: string; kind: string }> = params?.options ?? [];
    if (!turn) return { outcome: { outcome: "cancelled" } };
    const request: Partial<ApprovalPrompt> = params?._meta?.hackl ?? {};
    const reject = options.find((o) => o.kind.startsWith("reject"))?.optionId ?? "reject";
    const answer = normalize(await turn.request.requestApproval({
      title: request.title || String(params?.toolCall?.title ?? "Allow?"),
      detail: request.detail ?? "",
      approveLabel: request.approveLabel || "Allow",
      denyLabel: request.denyLabel || "Deny",
      prefix: request.prefix || undefined,
      risky: request.risky === true,
      scopes: request.prefix ? request.scopes : undefined,
    }));
    if (!answer.approved) return { outcome: { outcome: "selected", optionId: reject } };
    const scoped = request.prefix && answer.scope !== "once" && options.some((o) => o.optionId === answer.scope);
    return { outcome: { outcome: "selected", optionId: scoped ? answer.scope : "once" } };
  }
}

function normalize(answer: ApprovalAnswer | undefined): { approved: boolean; scope: ApprovalScope } {
  if (typeof answer === "boolean" || answer === undefined) return { approved: answer === true, scope: "once" };
  return { approved: answer.approved === true, scope: answer.scope ?? "once" };
}

// The open editor's text, unsaved changes included, else the file on disk.
async function readTextFile(path: string): Promise<{ content: string }> {
  const open = vscode.workspace.textDocuments.find((document) => document.uri.scheme === "file" && document.uri.fsPath === path);
  if (open) return { content: open.getText() };
  return { content: await fs.promises.readFile(path, "utf8") };
}

// One workspace edit of the whole document, so one undo reverts the agent's
// change, then a save; errors the language server reports afterwards go back
// to the agent.
async function writeTextFile(path: string, content: string): Promise<unknown> {
  const uri = vscode.Uri.file(path);
  const edit = new vscode.WorkspaceEdit();
  if (!fs.existsSync(path)) {
    edit.createFile(uri, { contents: Buffer.from(content, "utf8"), overwrite: false });
    if (!await vscode.workspace.applyEdit(edit)) throw new Error("VS Code rejected the workspace edit.");
    return { _meta: { hackl: { report: "" } } };
  }
  const document = await vscode.workspace.openTextDocument(uri);
  const before = errorKeys(vscode, uri);
  edit.replace(uri, new vscode.Range(document.positionAt(0), document.positionAt(document.getText().length)), content);
  if (!await vscode.workspace.applyEdit(edit)) throw new Error("VS Code rejected the workspace edit.");
  await document.save();
  return { _meta: { hackl: { report: await newErrorsReport(vscode, uri, before) } } };
}
