// Types and small helpers the extension shares with the hackl binary's
// protocol: basket targets, annotations, conversation messages and the
// session records the extension stores.
import * as path from "node:path";
import { pathToFileURL } from "node:url";

export type PromptMode = "ask" | "edit" | "work" | "agent" | "yolo";
export type ApprovalScope = "once" | "session" | "always";
export const APPROVAL_SCOPES: ApprovalScope[] = ["once", "session", "always"];
// A plain boolean is an answer for this one run.
export type ApprovalAnswer = boolean | { approved: boolean; scope?: ApprovalScope };

export function normalizeApproval(answer: ApprovalAnswer | undefined): { approved: boolean; scope: ApprovalScope } {
  if (typeof answer === "boolean" || answer === undefined) return { approved: answer === true, scope: "once" };
  const scope = answer.scope && APPROVAL_SCOPES.includes(answer.scope) ? answer.scope : "once";
  return { approved: answer.approved === true, scope };
}

// A message of the conversation, in the chat completions shape the binary
// keeps: tool calls and their results belong to the turn that made them.
export interface ConversationMessage {
  role: "system" | "user" | "assistant" | "tool";
  content: string;
  tool_calls?: { id: string; name: string; arguments: string }[];
  tool_call_id?: string;
}

export type BackendKind = "local" | "codex";

export interface BackendChoice {
  kind: BackendKind;
  model: string;
  endpoint?: string;
}

export function normalizeBackendChoice(value: unknown): BackendChoice | undefined {
  if (!value || typeof value !== "object") return undefined;
  const v = value as { kind?: unknown; model?: unknown; endpoint?: unknown };
  const kind = v.kind === "codex" ? "codex" : v.kind === "local" ? "local" : undefined;
  if (!kind) return undefined;
  const model = typeof v.model === "string" ? v.model : "";
  if (!model) return undefined;
  const endpoint = typeof v.endpoint === "string" ? v.endpoint : undefined;
  return { kind, model, endpoint };
}

export function pickAvailableModel(models: readonly string[], preferred?: string): string | undefined {
  const trimmed = preferred?.trim();
  if (trimmed && models.includes(trimmed)) return trimmed;
  return models[0];
}

// --- Context targets (the "basket") ---

export interface BaseTarget {
  id: string;
  addedAt: number;
  metadata?: Record<string, unknown>;
}

export interface SourceRangeTarget extends BaseTarget {
  kind: "source-range";
  uri: string;
  languageId: string;
  relativePath: string;
  startLine: number;
  startCharacter: number;
  endLine: number;
  endCharacter: number;
  text: string;
  truncated: boolean;
}

export interface MarkdownSectionTarget extends BaseTarget {
  kind: "markdown-section";
  uri: string;
  relativePath: string;
  startLine: number;
  endLine: number;
  headingPath: string[];
  text: string;
  truncated: boolean;
}

export interface StagedChangesTarget extends BaseTarget {
  kind: "staged-changes";
  workspaceRoot: string;
  files: string[];
  diff: string;
  diffTruncated: boolean;
}

export interface CommitTarget extends BaseTarget {
  kind: "commit";
  workspaceRoot: string;
  sha: string;
  subject: string;
  files: string[];
  diff: string;
  diffTruncated: boolean;
}

export type HacklTarget =
  | SourceRangeTarget
  | StagedChangesTarget
  | CommitTarget
  | MarkdownSectionTarget;

export interface BasketSnapshot {
  targets: HacklTarget[];
}

// --- Annotations (code-review comments) ---

export type AnnotationSeverity = "note" | "suggestion" | "warning" | "blocking";
export type AnnotationStatus = "open" | "resolved" | "dismissed";

export interface HacklAnnotation {
  id: string;
  // Creation-time hint only: the basket may have changed since.
  targetId?: string;
  uri: string;
  startLine: number;
  endLine: number;
  severity: AnnotationSeverity;
  message: string;
  rationale?: string;
  status: AnnotationStatus;
  authorType: "human" | "ai";
  aiModel?: string;
  createdAt: number;
}

export type AnnotationAuthor = Pick<HacklAnnotation, "authorType" | "aiModel">;

// An answer's annotations as the binary validated them against the targets.
export interface PromptAnnotations {
  items: Array<Pick<HacklAnnotation, "uri" | "startLine" | "endLine" | "severity" | "message" | "rationale" | "targetId">>;
  blocks: number;
  parseErrors: number;
  dropped: number;
}

// --- Resolved configuration shared by all frontends ---

export interface AutocompleteConfig {
  enabled: boolean;
  endpoint: string;
  endpointConfigured: boolean;
  model: string;
  maxTokens: number;
  debounceMs: number;
  // "auto": blocks after a block opener or on an empty line, else one line.
  multiLine: "auto" | "always" | "off";
  maxPredictMs: number;
  // Snippets from this many other recently used files of the same language.
  contextFiles: number;
  disabledLanguages: string[];
}

export interface HacklConfig {
  endpoint: string;
  endpointConfigured: boolean;
  model: string;
  enableThinking: boolean;
  debug: boolean;
  codexEnabled: boolean;
  codexCommand: string;
  codexModel: string;
  autocomplete: AutocompleteConfig;
}


export interface TargetRevealLocation {
  uri: string;
  startLine?: number;
  endLine?: number;
}

export function targetRevealLocation(target: HacklTarget): TargetRevealLocation | undefined {
  if (target.kind === "source-range" || target.kind === "markdown-section") {
    return {
      uri: target.uri,
      startLine: target.startLine,
      endLine: target.endLine,
    };
  }
  if (target.kind === "staged-changes" || target.kind === "commit") {
    const firstFile = revealFilesForTarget(target)[0];
    if (!firstFile) return undefined;
    return {
      uri: pathToFileURL(path.resolve(target.workspaceRoot, firstFile)).toString(),
    };
  }
  return undefined;
}

function revealFilesForTarget(target: HacklTarget): string[] {
  if (target.kind !== "staged-changes" && target.kind !== "commit") return [];
  const revealFiles = (target.metadata as { revealFiles?: unknown } | undefined)?.revealFiles;
  if (Array.isArray(revealFiles) && revealFiles.every((file): file is string => typeof file === "string")) {
    return revealFiles;
  }
  return target.files;
}

// Compact a backend model id for display. Requests still use the full id;
// only the GUI shows the short form.
//
//   unsloth/qwen3.8:27b@128k            -> qwen3.8:27b
//   qwen/qwen3-coder-next:80b-a3b-q4km   -> qwen3-coder-next
//   gpt-5.4-mini                         -> gpt-5.4-mini
//
// Drop the vendor prefix and @context suffix. When the name already carries a
// descriptor (hyphenated word, e.g. "coder-next") it is self-explanatory and
// the size is dropped; otherwise the total parameter size is appended so a bare
// family name like "qwen3.8" stays distinguishable.
export function shortModelLabel(id: string): string {
  if (!id) return id;
  const noVendor = id.includes("/") ? id.slice(id.lastIndexOf("/") + 1) : id;
  const noCtx = noVendor.split("@")[0];
  const colon = noCtx.indexOf(":");
  if (colon === -1) return noCtx;
  const name = noCtx.slice(0, colon);
  const params = noCtx.slice(colon + 1);
  const hasDescriptor = name.split("-").slice(1).some((seg) => /[a-zA-Z]/.test(seg));
  if (hasDescriptor) return name;
  const size = params.split("-").find((seg) => /^\d+(\.\d+)?b$/i.test(seg));
  return size ? `${name}:${size}` : name;
}


export interface HacklSessionRecord {
  id: string;
  createdAt: string;
  mode: PromptMode;
  endpoint?: string;
  model?: string;
  backendKind?: "local" | "codex";
  gitHead?: string;
  targets: HacklTarget[];
  answer?: string;
  annotations: HacklAnnotation[];
}

export interface AutocompleteServerStatus {
  state: "resolving" | "ready" | "unavailable";
  text: string;
  detail: string;
}

export interface StatusView {
  text: string;
  tooltip: string;
  warning: boolean;
}

// The autocomplete status bar item. Before the first suggestion in a file
// nothing runs yet, so nothing spins; while a local model starts, its
// progress shows.
export function autocompleteStatusView(enabled: boolean, server: AutocompleteServerStatus | undefined): StatusView {
  if (!enabled) return { text: "$(sparkle) Hackl AC", tooltip: "Inline autocomplete is off. Click to enable.", warning: false };
  if (!server) return { text: "$(sparkle) Hackl AC", tooltip: "Inline autocomplete starts with the first suggestion in a file. Click to turn off.", warning: false };
  if (server.state === "resolving") {
    const starting = server.detail.startsWith("Starting the local model");
    return { text: starting ? "$(loading~spin) Hackl AC: starting model" : "$(loading~spin) Hackl AC", tooltip: server.detail, warning: false };
  }
  if (server.state === "unavailable") return { text: "$(circle-slash) Hackl AC", tooltip: `${server.detail} Click to retry.`, warning: true };
  return { text: `$(sparkle-filled) ${server.text || "Hackl AC"}`, tooltip: `${server.detail} Click to turn off.`, warning: false };
}
