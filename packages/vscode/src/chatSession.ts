import type { ApprovalAnswer, ApprovalScope, ConversationMessage, PromptMode } from "./shared";
import type { BasketSnapshot, HacklTarget } from "./basket";
import type { HacklAnnotation } from "./annotations";

export const ALLOWED_WEBVIEW_COMMANDS: ReadonlySet<string> = new Set([
  "hackl.attachContext",
  "hackl.addSelectionToContext",
  "hackl.addCurrentFileToContext",
  "hackl.addMarkdownSectionToContext",
  "hackl.addStagedChangesToContext",
  "hackl.addLastCommitToContext",
  "hackl.clearContext",
  "hackl.discardLastAnnotations",
  "hackl.selectBackend",
]);

export function isAllowedWebviewCommand(command: string): boolean {
  return ALLOWED_WEBVIEW_COMMANDS.has(command);
}

export interface ChatIncomingMessage {
  type: string;
  prompt?: string;
  // Data URLs of images pasted into the composer.
  images?: unknown;
  mode?: PromptMode;
  approvalId?: string;
  approved?: boolean;
  scope?: ApprovalScope;
  value?: unknown;
  targetId?: string;
  createAnnotations?: boolean;
  backendKind?: "local" | "codex";
  model?: string;
}

export interface HacklRequestOptions {
  createAnnotations?: boolean;
  images?: string[];
}

// Only image data URLs from the webview, at most four.
export function promptImages(value: unknown): string[] | undefined {
  if (!Array.isArray(value)) return undefined;
  const images = value.filter((item): item is string => typeof item === "string" && /^data:image\/(?:png|jpeg|gif|webp|bmp);base64,/.test(item)).slice(0, 4);
  return images.length ? images : undefined;
}

// /review is a UI command: Ask mode, annotations and review targets. The
// binary words the request.
function isReviewCommand(input: string): boolean {
  return input.trim() === "/review";
}

export type ChatOutgoingMessage =
  | { type: "answer"; text: string; reasoning?: string; annotations?: HacklAnnotation[] }
  | ApprovalRequest
  | { type: "assistantDelta"; channel: "answer" | "reasoning"; text: string }
  | { type: "error" | "status"; text: string }
  | { type: "metrics"; inputTokens: number; maxContextTokens: number }
  | { type: "cleared" }
  | { type: "history"; entries: ConversationMessage[] }
  | { type: "basket"; targets: HacklTarget[] }
  | { type: "userPrompt"; text: string }
  | { type: "setPromptText"; text: string }
  | ChatState
  | { type: "focusInput" };

export type ChatPost = (message: ChatOutgoingMessage) => Thenable<unknown> | Promise<unknown>;

export interface ApprovalRequest {
  type: "approvalRequested";
  id: string;
  title: string;
  detail: string;
  approveLabel: string;
  denyLabel: string;
  prefix?: string;
  risky?: boolean;
  scopes?: ApprovalScope[];
}

export interface ChatAnswer {
  prompt?: string;
  content: string;
  reasoning?: string;
  transcript?: ConversationMessage[];
  annotations?: HacklAnnotation[];
}

export type PromptProgress =
  | { type: "phase"; text: string; inputTokens?: number; maxContextTokens?: number }
  | { type: "target"; endpoint: string; model: string }
  | { type: "delta"; channel: "answer" | "reasoning"; text: string };

export interface ChatBackendsState {
  local: { available: boolean; endpoint?: string; model?: string; models: string[] };
  codex: { available: boolean; models: string[]; authMode: "chatgpt" | "apikey" | "none"; needsLogin: boolean };
  current: { kind: "local" | "codex"; model?: string };
  // Short display labels of model ids, from the binary.
  labels: Record<string, string>;
}

// The binary's answer to _hackl/backends: what the chat shows, plus the
// backend a prompt goes to or why it cannot.
export interface BackendsState extends ChatBackendsState {
  prompt?: { kind: "local" | "codex"; model?: string };
  error?: string;
}

export interface ChatState {
  type: "state";
  enableThinking?: boolean;
  connected?: boolean;
  endpoint?: string;
  model?: string;
  endpointApprovalRequired?: boolean;
  backends?: ChatBackendsState;
}

export type ApprovalRequester = (request: Omit<ApprovalRequest, "type" | "id">) => Promise<ApprovalAnswer>;

export interface PromptHandlerArgs {
  prompt: string;
  mode: PromptMode;
  progress: (event: PromptProgress) => void;
  requestApproval: ApprovalRequester;
  signal?: AbortSignal;
  targets?: HacklTarget[];
  options?: HacklRequestOptions;
}

export type PromptHandler = (args: PromptHandlerArgs) => Promise<ChatAnswer | string>;
export type ReviewTargetResolver = () => Promise<HacklTarget[] | { error: string }>;

// The conversation lives in the binary's session for the workspace folder.
export interface Conversation {
  history(root: string): Promise<ConversationMessage[]>;
  clear(root: string): Promise<void>;
  undo(root: string): Promise<{ ok: boolean; message: string }>;
}

export interface BasketBridge {
  snapshot(): BasketSnapshot;
  onDidChange(listener: (snapshot: BasketSnapshot) => void): { dispose(): void };
  remove(id: string): void;
  clear(): void;
  reveal?(id: string): void;
}

export class ChatSession {
  private currentController: AbortController | undefined;
  private basketSubscription: { dispose(): void } | undefined;

  constructor(
    private readonly onPrompt: PromptHandler,
    private readonly basket?: BasketBridge,
    private readonly resolveReviewTargets?: ReviewTargetResolver,
    private readonly workspaceRoot?: () => string | undefined,
    private readonly conversation?: Conversation,
  ) {}

  dispose(): void {
    this.basketSubscription?.dispose();
    this.basketSubscription = undefined;
  }

  async runDirect(
    prompt: string,
    mode: PromptMode,
    options: HacklRequestOptions,
    post: ChatPost,
  ): Promise<void> {
    await post({ type: "userPrompt", text: prompt });
    await this.handlePrompt(prompt, mode, options, post);
  }

  // Puts the files back to before the last agent turn that changed them.
  private async undo(post: ChatPost): Promise<void> {
    const root = this.workspaceRoot?.();
    if (!root) {
      await post({ type: "error", text: "Open a folder to undo agent changes." });
      return;
    }
    if (!this.conversation) {
      await post({ type: "error", text: "Undo is not available." });
      return;
    }
    const result = await this.conversation.undo(root);
    await post(result.ok ? { type: "answer", text: result.message } : { type: "error", text: result.message });
  }

  async handle(message: ChatIncomingMessage, post: ChatPost): Promise<void> {
    if (message.type === "ready") {
      await post({ type: "history", entries: await this.loadHistory() });
      if (this.basket) {
        if (!this.basketSubscription) {
          this.basketSubscription = this.basket.onDidChange((snap) => {
            void post({ type: "basket", targets: snap.targets });
          });
        }
        const snap = this.basket.snapshot();
        await post({ type: "basket", targets: snap.targets });
      }
      return;
    }
    if (message.type === "clear") {
      this.currentController?.abort();
      const root = this.workspaceRoot?.();
      if (root) await this.conversation?.clear(root);
      await post({ type: "cleared" });
      return;
    }
    if (message.type === "cancel") {
      this.currentController?.abort();
      this.rejectApprovals();
      return;
    }
    if (message.type === "approvalResponse" && message.approvalId) {
      this.resolveApproval(message.approvalId, { approved: Boolean(message.approved), scope: message.scope });
      return;
    }
    if (message.type === "removeTarget" && message.targetId) {
      this.basket?.remove(message.targetId);
      return;
    }
    if (message.type === "revealTarget" && message.targetId) {
      this.basket?.reveal?.(message.targetId);
      return;
    }
    if (message.type === "clearBasket") {
      this.basket?.clear();
      return;
    }
    if (message.type === "prompt") {
      await this.handlePrompt(
        message.prompt,
        normalizeMode(message.mode),
        { createAnnotations: Boolean(message.createAnnotations), images: promptImages(message.images) },
        post,
      );
    }
  }

  private async handlePrompt(
    rawPrompt: string | undefined,
    mode: PromptMode,
    options: HacklRequestOptions,
    post: ChatPost,
  ): Promise<void> {
    if (rawPrompt?.trim() === "/undo") {
      await this.undo(post);
      return;
    }
    const prompt = rawPrompt?.trim() ?? "";
    const review = isReviewCommand(prompt);
    const hasAnnotationContext = hasAnnotationNoteTargets(this.basket?.snapshot().targets ?? []);
    if (!prompt && !options.createAnnotations && !hasAnnotationContext) {
      return;
    }
    const effectiveMode = review ? "ask" : mode;
    const effectiveOptions = review ? { ...options, createAnnotations: true } : options;

    await post({ type: "status", text: "Preprocessing..." });
    const controller = new AbortController();
    this.currentController = controller;
    try {
      const targets = await this.targetsForPrompt(review);
      if ("error" in targets) {
        await post({ type: "error", text: targets.error });
        return;
      }
      if (review) {
        await post({ type: "status", text: describeReviewTargets(targets) });
      }
      const progress = (event: PromptProgress) => {
        if (controller.signal.aborted) return;
        for (const message of progressToMessages(event)) {
          void post(message);
        }
      };
      const requestApproval = (request: Omit<ApprovalRequest, "type" | "id">) => this.requestApproval(request, post);
      const rawAnswer = await this.onPrompt({
        prompt,
        mode: effectiveMode,
        progress,
        requestApproval,
        signal: controller.signal,
        targets,
        options: effectiveOptions,
      });
      if (controller.signal.aborted) return;
      const answer = normalizeAnswer(rawAnswer);
      const out: ChatOutgoingMessage = { type: "answer", text: answer.content, reasoning: answer.reasoning };
      if (answer.annotations && answer.annotations.length > 0) {
        (out as { annotations?: HacklAnnotation[] }).annotations = answer.annotations;
      }
      await post(out);
    } catch (error) {
      if (controller.signal.aborted || isAbortError(error)) {
        return;
      }
      const text = error instanceof Error ? error.message : String(error);
      await post({ type: "error", text });
    } finally {
      if (this.currentController === controller) {
        this.currentController = undefined;
      }
      this.rejectApprovals();
    }
  }

  private async loadHistory(): Promise<ConversationMessage[]> {
    const root = this.workspaceRoot?.();
    if (!root || !this.conversation) return [];
    return this.conversation.history(root).catch(() => []);
  }

  private async targetsForPrompt(review: boolean): Promise<HacklTarget[] | { error: string }> {
    if (review) {
      if (this.resolveReviewTargets) return this.resolveReviewTargets();
      const targets = this.basket?.snapshot().targets ?? [];
      return targets.length > 0 ? targets : { error: "Select code or attach context first." };
    }
    return this.basket?.snapshot().targets ?? [];
  }

  private readonly approvals = new Map<string, (answer: ApprovalAnswer) => void>();
  private nextApprovalId = 1;

  private async requestApproval(
    request: Omit<ApprovalRequest, "type" | "id">,
    post: ChatPost,
  ): Promise<ApprovalAnswer> {
    const id = String(this.nextApprovalId++);
    await post({ ...request, type: "approvalRequested", id });
    return new Promise((resolve) => {
      this.approvals.set(id, resolve);
    });
  }

  private resolveApproval(id: string, answer: ApprovalAnswer): void {
    const resolve = this.approvals.get(id);
    if (!resolve) {
      return;
    }
    this.approvals.delete(id);
    resolve(answer);
  }

  private rejectApprovals(): void {
    for (const resolve of this.approvals.values()) {
      resolve(false);
    }
    this.approvals.clear();
  }
}

function hasAnnotationNoteTargets(targets: HacklTarget[]): boolean {
  return targets.some((target) => Boolean((target.metadata as { note?: string } | undefined)?.note));
}

function describeReviewTargets(targets: HacklTarget[]): string {
  const lines = ["Reviewing:"];
  for (const target of targets) {
    lines.push(`- ${describeReviewTarget(target)}`);
  }
  return lines.join("\n");
}

function describeReviewTarget(target: HacklTarget): string {
  if (target.kind === "staged-changes") {
    return `staged changes: ${target.files.length} file${target.files.length === 1 ? "" : "s"}`;
  }
  if (target.kind === "source-range") {
    return `${target.relativePath} lines ${target.startLine}-${target.endLine}`;
  }
  if (target.kind === "markdown-section") {
    const heading = target.headingPath.length ? ` section "${target.headingPath.join(" > ")}"` : "";
    return `${target.relativePath}${heading} lines ${target.startLine}-${target.endLine}`;
  }
  return `commit ${target.sha.slice(0, 7)}: ${target.files.length} file${target.files.length === 1 ? "" : "s"}`;
}

function normalizeMode(mode: PromptMode | undefined): PromptMode {
  if (mode === "yolo" || mode === "agent" || mode === "work" || mode === "edit") {
    return mode;
  }
  return "ask";
}

function isAbortError(error: unknown): boolean {
  return error instanceof Error && (error.name === "AbortError" || error.message === "Cancelled");
}

function normalizeAnswer(answer: ChatAnswer | string): ChatAnswer {
  return typeof answer === "string" ? { content: answer } : answer;
}

function progressToMessages(event: PromptProgress): ChatOutgoingMessage[] {
  if (event.type === "target") {
    return [{
      type: "state",
      connected: true,
      endpoint: event.endpoint,
      model: event.model,
      endpointApprovalRequired: false,
    }];
  }
  if (event.type === "delta") {
    return [{ type: "assistantDelta", channel: event.channel, text: event.text }];
  }
  const messages: ChatOutgoingMessage[] = [{ type: "status", text: event.text }];
  if (event.inputTokens !== undefined && event.maxContextTokens !== undefined) {
    messages.push({
      type: "metrics",
      inputTokens: event.inputTokens,
      maxContextTokens: event.maxContextTokens,
    });
  }
  return messages;
}
