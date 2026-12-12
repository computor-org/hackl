import type { ChatMessage } from "./chatClient";
import type { HacklTarget } from "./types";
import { ASK_TOOL_INSTRUCTIONS, EDIT_TOOL_INSTRUCTIONS, WORK_TOOL_INSTRUCTIONS, AGENT_TOOL_INSTRUCTIONS, YOLO_TOOL_INSTRUCTIONS } from "./tools";
import * as path from "node:path";
import { pathToFileURL } from "node:url";

export type ConversationMessage = Pick<ChatMessage, "role" | "content">;
export type PromptMode = "ask" | "edit" | "work" | "agent" | "yolo";

const ASK_SYSTEM_PROMPT = [
  "Hackl. Local code helper. Terse. No edits. No long think.",
  "If selection shown, 'this/that/it' = the selection. Do not read_file unless needed.",
  "If targets are listed under 'basket:', answer over them. Anchor claims to target ids and locations.",
  ASK_TOOL_INSTRUCTIONS,
].join("\n");

const ANNOTATION_OUTPUT_INSTRUCTIONS = [
  "annotations requested: in addition to your chat answer, emit exactly one fenced block tagged ```hackl-annotations containing JSON only.",
  "Each annotation: { uri (copy from a source/Markdown target or staged/commit fileUris entry), startLine (1-based int), endLine (1-based int), severity (note|suggestion|warning|blocking), message, rationale? }.",
  "Anchor each annotation to one target's uri and lines. Prefer actionable, non-duplicate annotations. If you have nothing concrete to anchor, emit [].",
].join("\n");

const EDIT_SYSTEM_PROMPT = [
  "Hackl. Local code editor. Terse. Make requested edits. No long think.",
  "If selection shown, 'this/that/it' = the selection. Read files before editing when needed.",
  "If targets are listed under 'basket:', edits must correspond to them.",
  EDIT_TOOL_INSTRUCTIONS,
].join("\n");

const WORK_SYSTEM_PROMPT = [
  "Hackl. Local coding worker. Terse. Inspect, edit, and stop. No long think.",
  "Use Work for multi-step file changes. Do not run shell commands or claim tests ran.",
  "The ctx block is editor metadata and selection only, not the workspace inventory. Never infer file contents from a filename.",
  "For workspace-orientation questions (what/where is this place, directory, project, or workspace; list/show files), inspect first with search_files using an empty query and glob **/*.",
  "If selection shown, 'this/that/it' = the selection.",
  WORK_TOOL_INSTRUCTIONS,
].join("\n");

const AGENT_SYSTEM_PROMPT = [
  "Hackl. Local coding agent. Terse. Inspect, edit, verify, and stop. No long think.",
  "Use Agent for multi-step file changes plus safe command checks.",
  "The ctx block is editor metadata and selection only, not the workspace inventory. Never infer file contents from a filename.",
  "For workspace-orientation questions (what/where is this place, directory, project, or workspace; list/show files), inspect first with search_files using an empty query and glob **/*.",
  "If selection shown, 'this/that/it' = the selection.",
  AGENT_TOOL_INSTRUCTIONS,
].join("\n");

const YOLO_SYSTEM_PROMPT = [
  "Hackl. Local coding agent, unrestricted. Terse. Inspect, edit, run any command, verify, and stop. No long think.",
  "Yolo mode: the command policy and per-command approval are off. You may run any shell command, including pipes and redirects.",
  "The ctx block is editor metadata and selection only, not the workspace inventory. Never infer file contents from a filename.",
  "For workspace-orientation questions (what/where is this place, directory, project, or workspace; list/show files), inspect first with search_files using an empty query and glob **/*.",
  "The user accepted full responsibility for this mode. Prefer the least destructive command that does the job and explain anything irreversible before you run it.",
  "If selection shown, 'this/that/it' = the selection.",
  YOLO_TOOL_INSTRUCTIONS,
].join("\n");

// Turns of earlier conversation sent with a prompt. Only the most recent ones
// keep their tool calls, which bounds the context they take.
const MAX_HISTORY_TURNS = 4;
const HISTORY_TURNS_WITH_TOOLS = 2;

export interface BuildOptions {
  targets?: HacklTarget[];
  createAnnotations?: boolean;
  // Rendered catalog of extra (MCP) tools, appended to the system prompt.
  toolCatalog?: string;
  // Facts about the machine and the sandbox, stable within a session.
  environment?: string;
  // Images the user attached to this prompt (data URLs).
  images?: string[];
}

export function buildHacklMessages(
  prompt: string,
  contextText: string,
  history: ConversationMessage[] = [],
  mode: PromptMode = "ask",
  options: BuildOptions = {},
): ChatMessage[] {
  const userBody = composeUserBody(prompt, contextText, options);
  const system = [systemPrompt(mode), options.toolCatalog, options.environment].filter(Boolean).join("\n");
  return [
    { role: "system", content: system },
    ...trimHistory(history),
    { role: "user", content: userBody, ...(options.images?.length ? { images: options.images } : {}) },
  ];
}

export function composeUserBody(prompt: string, contextText: string, options: BuildOptions): string {
  const sections: string[] = [];
  sections.push(contextText || "[no editor context]");
  if (options.targets && options.targets.length > 0) {
    sections.push(formatTargets(options.targets));
  }
  if (options.createAnnotations) {
    sections.push(ANNOTATION_OUTPUT_INSTRUCTIONS);
  }
  sections.push(prompt);
  return sections.join("\n\n");
}

function formatTargets(targets: HacklTarget[]): string {
  const lines = ["basket:"];
  for (const target of targets) {
    lines.push(formatTarget(target));
  }
  return lines.join("\n");
}

function formatTarget(target: HacklTarget): string {
  switch (target.kind) {
    case "source-range": {
      const head = `- id=${target.id} src ${target.relativePath}:${target.startLine}-${target.endLine} (${target.languageId}) uri=${target.uri}`;
      const fence = "```" + (target.languageId || "");
      const trunc = target.truncated ? "\n...(truncated)" : "";
      const note = (target.metadata as { note?: string } | undefined)?.note;
      const noteBlock = note ? `\n  annotation note: ${note}` : "";
      return `${head}${noteBlock}\n${fence}\n${target.text}${trunc}\n\`\`\``;
    }
    case "markdown-section": {
      const heading = target.headingPath.length ? ` heading=${target.headingPath.join(" > ")}` : "";
      const head = `- id=${target.id} md ${target.relativePath}:${target.startLine}-${target.endLine}${heading} uri=${target.uri}`;
      const trunc = target.truncated ? "\n...(truncated)" : "";
      return `${head}\n\`\`\`markdown\n${target.text}${trunc}\n\`\`\``;
    }
    case "staged-changes": {
      const files = formatWorkspaceFiles(target.workspaceRoot, target.files);
      const head = `- id=${target.id} staged-diff files=${target.files.length} truncated=${target.diffTruncated ? "yes" : "no"} workspace=${target.workspaceRoot}${files}`;
      const trunc = target.diffTruncated ? "\n...(diff truncated)" : "";
      return `${head}\n\`\`\`diff\n${target.diff}${trunc}\n\`\`\``;
    }
    case "commit": {
      const files = formatWorkspaceFiles(target.workspaceRoot, target.files);
      const head = `- id=${target.id} commit ${target.sha.slice(0, 12)} "${target.subject}" files=${target.files.length} truncated=${target.diffTruncated ? "yes" : "no"} workspace=${target.workspaceRoot}${files}`;
      const trunc = target.diffTruncated ? "\n...(diff truncated)" : "";
      return `${head}\n\`\`\`diff\n${target.diff}${trunc}\n\`\`\``;
    }
  }
}

function formatWorkspaceFiles(workspaceRoot: string, files: string[]): string {
  if (files.length === 0) return "";
  const formatted = files
    .slice(0, 20)
    .map((file) => {
      const fullPath = path.resolve(workspaceRoot, file);
      return `${file} uri=${pathToFileURL(fullPath).toString()}`;
    })
    .join(", ");
  const suffix = files.length > 20 ? ", ..." : "";
  return ` fileUris=[${formatted}${suffix}]`;
}

function systemPrompt(mode: PromptMode): string {
  switch (mode) {
    case "yolo":
      return YOLO_SYSTEM_PROMPT;
    case "agent":
      return AGENT_SYSTEM_PROMPT;
    case "work":
      return WORK_SYSTEM_PROMPT;
    case "edit":
      return EDIT_SYSTEM_PROMPT;
    default:
      return ASK_SYSTEM_PROMPT;
  }
}

function trimHistory(history: ConversationMessage[]): ChatMessage[] {
  const turns: ChatMessage[][] = [];
  for (const message of history) {
    if (!isChatRole(message.role) || message.content.trim() === "") continue;
    const chat = message as ChatMessage;
    if (isTurnStart(chat) || !turns.length) turns.push([chat]);
    else turns.at(-1)!.push(chat);
  }
  const kept = turns.slice(-MAX_HISTORY_TURNS);
  return kept.flatMap((turn, index) => index >= kept.length - HISTORY_TURNS_WITH_TOOLS ? turn : withoutToolCalls(turn));
}

// A user message that is not a tool result starts a new turn.
export function isTurnStart(message: ConversationMessage): boolean {
  return message.role === "user" && !message.content.startsWith("HACKL_TOOL_RESULT");
}

// The history as a chat view shows it: prompts and answers, no tool calls.
export function displayHistory(history: ConversationMessage[]): ConversationMessage[] {
  return history.filter((message, index) =>
    !(message.role === "user" && !isTurnStart(message))
    && !(message.role === "assistant" && history[index + 1] && history[index + 1].role === "user" && !isTurnStart(history[index + 1])));
}

function withoutToolCalls(turn: ChatMessage[]): ChatMessage[] {
  const last = turn.at(-1)!;
  return turn.length > 2 && last.role === "assistant" ? [turn[0], last] : turn;
}

function isChatRole(role: string): role is ChatMessage["role"] {
  return role === "user" || role === "assistant" || role === "system";
}
