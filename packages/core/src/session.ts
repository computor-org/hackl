import { APPROVAL_SCOPES, allowForSession, allowedCommandPrefixes, persistAllowedCommand } from "./commandApprovals";
import { discoverSkills, readSkill, renderSkillCatalog, skillDirs } from "./skills";
import { environmentBlock } from "./environment";
import { readInstructions, type InstructionFile } from "./instructions";
import { createCheckpointStore } from "./checkpoints";
import { privatePathFor, privateWorkspaceRefusal } from "./privacy";
import { normalizeApproval, type ApprovalAnswer } from "./commandApprovals";
import type { ApprovalPrompt } from "./toolRunner";
import type { SandboxConfig } from "./sandbox";
import type { ChatBackend, ChatMessage } from "./chatClient";
import type { WorkspaceToolHost } from "./toolRunner";
import { createWorkspaceToolRunner } from "./toolRunner";
import { completeWithTools, ToolLoopAnswer } from "./toolLoop";
import { buildHacklMessages, ConversationMessage, PromptMode } from "./prompt";
import { renderToolCatalog } from "./toolCatalog";
import { estimateChatTokens, formatTokenBudget } from "./tokenBudget";
import type { McpManager } from "./mcp/manager";
import type { HacklTarget } from "./types";
import type { ToolRequest, ToolResult } from "./tools";
import type { DebugLog } from "./debugLog";

// Approval surfaced to a frontend (terminal prompt, VS Code chat, WebUI). For
// commands it carries the prefix and the scopes (once, session, always) the
// frontend may offer; the answer may name the chosen scope.
export type ApprovalRequest = ApprovalPrompt;

// Serializable turn events. A future HTTP/SSE server forwards these verbatim;
// the CLI and VS Code extension render them. Keep every field JSON-plain.
export type SessionEvent =
  | { type: "phase"; text: string }
  | { type: "tool_result"; name: string; args: string; ok: boolean; reason?: string }
  | { type: "delta"; channel: "answer" | "reasoning"; text: string }
  | { type: "token_budget"; inputTokens: number; maxContextTokens: number }
  | { type: "done"; content: string; reasoning?: string }
  | { type: "error"; message: string };

export interface SessionConfig {
  maxToolFileChars: number;
  maxContextTokens: number;
  sandbox?: SandboxConfig;
  // Set when the backend sends prompts off this machine (Codex, a hosted
  // gateway); private workspaces are then refused.
  remoteBackend?: boolean;
  privatePaths?: readonly string[];
  // False when the model cannot take images; undefined when unknown.
  vision?: boolean;
}

export interface SessionDeps {
  backend: ChatBackend;
  workspace: WorkspaceToolHost;
  config: SessionConfig;
  mcp?: McpManager;
  requestApproval?: (request: ApprovalRequest) => Promise<ApprovalAnswer>;
  debug?: DebugLog;
}

export interface PromptInput {
  prompt: string;
  contextText: string;
  mode: PromptMode;
  targets?: HacklTarget[];
  history?: ConversationMessage[];
  createAnnotations?: boolean;
  maxToolCalls?: number;
  signal?: AbortSignal;
  // Images attached to the prompt (data URLs).
  images?: string[];
}

// Default tool-call budget for one turn when nothing overrides it. Configurable
// via the CLI (--max-tool-calls, HACKL_MAX_TOOL_CALLS, config.json) and the
// VS Code hackl.maxToolCalls setting.
export const DEFAULT_MAX_TOOL_CALLS = 128;

interface ModePermissions {
  allowSearch: boolean;
  allowEdits: boolean;
  allowCommands: boolean;
  // Yolo: skip the command policy and per-command approval; run any command.
  yolo: boolean;
}

function permissionsForMode(mode: PromptMode): ModePermissions {
  switch (mode) {
    case "yolo":
      return { allowSearch: true, allowEdits: true, allowCommands: true, yolo: true };
    case "agent":
      return { allowSearch: true, allowEdits: true, allowCommands: true, yolo: false };
    case "work":
      return { allowSearch: true, allowEdits: true, allowCommands: false, yolo: false };
    case "edit":
      return { allowSearch: true, allowEdits: true, allowCommands: false, yolo: false };
    default:
      return { allowSearch: true, allowEdits: false, allowCommands: false, yolo: false };
  }
}

// Run one agent turn. The shared orchestrator used by every frontend: it builds
// the prompt (with the MCP tool catalog), wires built-in + MCP tools through one
// approval gate, drives the tool loop, and streams events to onEvent.
// Tools that may change files; the turn's checkpoint is taken before the first.
const CHANGING_TOOLS = new Set(["replace_text", "create_file", "run_command"]);

// A text-only model gets a note instead of the image, so it can say so.
function withoutImages(result: ToolResult): ToolResult {
  if (!result.images?.length) return result;
  return { ok: false, content: "This model cannot see images. Load a multimodal model (with its projector) to read them." };
}

export async function runHacklPrompt(
  deps: SessionDeps,
  input: PromptInput,
  onEvent: (event: SessionEvent) => void,
): Promise<ToolLoopAnswer> {
  const privatePath = deps.config.remoteBackend ? privatePathFor(deps.workspace.root(), deps.config.privatePaths ?? []) : undefined;
  if (privatePath) {
    const message = privateWorkspaceRefusal(deps.workspace.root()!, privatePath);
    onEvent({ type: "error", message });
    return { content: message };
  }
  const permissions = permissionsForMode(input.mode);
  const mcpTools = deps.mcp?.tools() ?? [];

  const runTool = createWorkspaceToolRunner({
    maxFileChars: deps.config.maxToolFileChars,
    allowSearch: permissions.allowSearch,
    allowEdits: permissions.allowEdits,
    allowCommands: permissions.allowCommands,
    yolo: permissions.yolo,
    requestApproval: deps.requestApproval,
    workspace: deps.workspace,
    signal: input.signal,
    sandbox: deps.config.sandbox,
  });
  const checkpoints = createCheckpointStore(deps.workspace.root(), input.prompt);
  const skills = discoverSkills(skillDirs(deps.workspace.root()));
  const recordingRunTool = async (request: ToolRequest): Promise<ToolResult> => {
    if (request.name === "read_skill") return readSkill(skills, request.skill, request.file);
    if (request.name === "read_file" && deps.config.vision === false) return withoutImages(await runTool(request));
    if (CHANGING_TOOLS.has(request.name) && permissions.allowEdits) await checkpoints.beforeChange();
    return runTool(request);
  };
  const orientation = await collectWorkspaceOrientation(input, runTool, onEvent);
  const toolRunner = orientation?.ok
    ? cacheWorkspaceOrientation(orientation.content, recordingRunTool)
    : recordingRunTool;
  const instructions = readInstructions(deps.workspace.root());
  const contextText = renderWorkspaceContext(input.contextText, deps.workspace.root(), orientation, instructions);

  const messages: ChatMessage[] = buildHacklMessages(
    input.prompt,
    contextText,
    input.history ?? [],
    input.mode,
    {
      targets: input.targets,
      createAnnotations: input.createAnnotations,
      toolCatalog: [renderSkillCatalog(skills), renderToolCatalog(mcpTools)].filter(Boolean).join("\n"),
      environment: environmentBlock(input.mode, deps.workspace.root(), deps.config.sandbox),
      images: deps.config.vision === false ? undefined : input.images,
    },
  );
  const inputTokens = estimateChatTokens(messages);
  onEvent({ type: "token_budget", inputTokens, maxContextTokens: deps.config.maxContextTokens });
  onEvent({ type: "phase", text: `Prompt ready · ${formatTokenBudget(inputTokens, deps.config.maxContextTokens)}` });

  const extraTools = deps.mcp && mcpTools.length
    ? {
        names: deps.mcp.toolNames(),
        run: (name: string, args: Record<string, unknown>): Promise<ToolResult> =>
          approveThenCallMcp(deps, name, args),
      }
    : undefined;

  try {
    const answer = await completeWithTools({
      backend: deps.backend,
      messages,
      runTool: toolRunner,
      extraTools,
      maxToolCalls: input.maxToolCalls ?? DEFAULT_MAX_TOOL_CALLS,
      maxContextTokens: deps.config.maxContextTokens,
      debug: deps.debug,
      signal: input.signal,
      progress: (event) => {
        if (event.type === "delta") {
          onEvent({ type: "delta", channel: event.channel, text: event.text });
          return;
        }
        if (event.type === "tool_result") {
          onEvent({ type: "tool_result", name: event.name, args: event.args, ok: event.ok, reason: event.reason });
          return;
        }
        if (event.inputTokens !== undefined && event.maxContextTokens !== undefined) {
          onEvent({ type: "token_budget", inputTokens: event.inputTokens, maxContextTokens: event.maxContextTokens });
        }
        onEvent({ type: "phase", text: event.text });
      },
    });
    onEvent({ type: "done", content: answer.content, reasoning: answer.reasoning });
    return answer;
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    onEvent({ type: "error", message });
    throw error;
  }
}

async function collectWorkspaceOrientation(
  input: PromptInput,
  runTool: (request: ToolRequest) => Promise<ToolResult>,
  onEvent: (event: SessionEvent) => void,
): Promise<ToolResult | undefined> {
  if (!canInspectWorkspace(input.mode) || !isWorkspaceOrientationPrompt(input.prompt)) {
    return undefined;
  }
  onEvent({ type: "phase", text: "Inspecting workspace files..." });
  try {
    return await runTool({ name: "search_files", query: "", glob: "**/*", max_results: 50 });
  } catch (error) {
    return { ok: false, content: `Workspace listing failed: ${error instanceof Error ? error.message : String(error)}` };
  }
}

function cacheWorkspaceOrientation(
  content: string,
  runTool: (request: ToolRequest) => Promise<ToolResult>,
): (request: ToolRequest) => Promise<ToolResult> {
  return async (request) => {
    if (request.name !== "search_files" || request.query.trim() !== "") {
      return runTool(request);
    }
    const lines = content.split("\n");
    const limit = request.max_results ?? lines.length;
    return { ok: true, content: lines.slice(0, limit).join("\n") };
  };
}

function canInspectWorkspace(mode: PromptMode): boolean {
  return mode === "work" || mode === "agent" || mode === "yolo";
}

export function isWorkspaceOrientationPrompt(prompt: string): boolean {
  const normalized = prompt.toLowerCase().replace(/[^a-z0-9]+/g, " ").trim();
  return /\b(?:list|show|enumerate)\b.*\bfiles?\b/.test(normalized)
    || /\bwhat\s+is\s+this\s+(?:place|directory|folder|workspace|project|repo|repository)\b/.test(normalized)
    || /\bwhat\s+is\s+in\s+(?:this|the)\s+(?:directory|folder|workspace|project|repo|repository)\b/.test(normalized)
    || /\bwhere\s+am\s+i\b/.test(normalized)
    || /\b(?:current|working)\s+(?:directory|folder|workspace|project|repo|repository)\b/.test(normalized);
}

// The agent-instruction file of the repository, as Codex and Claude Code read
// it. AGENTS.md wins over CLAUDE.md; long files are cut rather than skipped.
function renderWorkspaceContext(
  contextText: string,
  root: string | undefined,
  orientation: ToolResult | undefined,
  instructions: InstructionFile[],
): string {
  const sections = [`workspace root: ${root ?? "[no workspace folder]"}`, contextText || "[no editor context]"];
  for (const file of instructions) {
    sections.push(`${file.label}, follow them unless the user says otherwise:\n${file.text}`);
  }
  if (orientation) {
    sections.push([
      "workspace files (collected by Hackl):",
      orientation.content,
      "Use this inventory for orientation; do not repeat an empty search unless more detail is needed.",
    ].join("\n"));
  }
  return sections.join("\n\n");
}

// MCP tools are untrusted by default: every call goes through the approval
// gate, and like a command prefix a tool can be allowed for the session or
// always ("mcp:server__tool" in commands.allow).
async function approveThenCallMcp(
  deps: SessionDeps,
  name: string,
  args: Record<string, unknown>,
): Promise<ToolResult> {
  const prefix = `mcp:${name.replace(/^mcp__/, "")}`;
  if (!allowedCommandPrefixes().has(prefix)) {
    const answer = normalizeApproval(await deps.requestApproval?.({
      title: "Run MCP tool?",
      detail: `${name}\n\n${summarizeArgs(args)}`,
      approveLabel: "Run",
      denyLabel: "Deny",
      prefix,
      scopes: APPROVAL_SCOPES,
    }));
    if (!answer.approved) {
      return { ok: false, content: "MCP tool call denied by user." };
    }
    if (answer.scope !== "once") allowForSession(prefix);
    if (answer.scope === "always") persistAllowedCommand(prefix);
  }
  return deps.mcp!.callTool(name, args);
}

function summarizeArgs(args: Record<string, unknown>): string {
  try {
    const json = JSON.stringify(args);
    return json.length > 500 ? `${json.slice(0, 500)}...` : json;
  } catch {
    return "(unserializable arguments)";
  }
}
