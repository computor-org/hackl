import type { ChatBackend, ChatDelta, ChatMessage } from "./chatClient";
import { splitReasoning } from "./reasoning";
import { estimateChatTokens, formatTokenBudget } from "./tokenBudget";
import {
  compactMessagesIfNeeded,
  DEFAULT_COMPACT_KEEP_TURNS,
  DEFAULT_COMPACT_SUMMARY_TOKENS,
  DEFAULT_MAX_COMPACTIONS,
} from "./contextCompaction";
import {
  buildToolResultMessage,
  parseAnyToolRequest,
  isMcpToolRequest,
  AnyToolRequest,
  ToolRequest,
  ToolResult,
} from "./tools";
import type { DebugLog } from "./debugLog";
import { commandLine } from "./commandPolicy";
import { containsForeignToolCall } from "./foreignToolCalls";
import { looksLikeShellLine } from "./shellChain";
import type { ConversationMessage } from "./prompt";

export type ToolRunner = (request: ToolRequest) => Promise<ToolResult>;

// Extra (non-built-in) tools, e.g. MCP. The loop offers their names to the
// parser and routes their calls to run(); descriptions are injected into the
// system prompt by the caller (see renderToolCatalog in toolRegistry).
export interface ExtraTools {
  names: ReadonlySet<string>;
  run: (name: string, args: Record<string, unknown>) => Promise<ToolResult>;
}

export type PromptProgress =
  | { type: "phase"; text: string; inputTokens?: number; maxContextTokens?: number }
  | { type: "tool_result"; name: string; args: string; ok: boolean; reason?: string }
  | { type: "delta"; channel: "answer" | "reasoning"; text: string };

export interface ToolLoopOptions {
  backend: ChatBackend;
  messages: ChatMessage[];
  runTool: ToolRunner;
  extraTools?: ExtraTools;
  maxToolCalls: number;
  maxContextTokens?: number;
  compactKeepTurns?: number;
  compactSummaryTokens?: number;
  maxCompactions?: number;
  progress?: (event: PromptProgress) => void;
  debug?: DebugLog;
  signal?: AbortSignal;
}

export interface ToolLoopAnswer {
  content: string;
  reasoning?: string;
  // The turn's tool calls and their results, for the conversation history.
  transcript?: ConversationMessage[];
}

// Messages a finished turn adds to the history after the user's prompt.
// Without the tool calls, a later turn sees earlier answers quoting command
// output but no tool call, and the model imitates that by inventing output.
export function historyMessages(answer: ToolLoopAnswer): ConversationMessage[] {
  return [...(answer.transcript ?? []), { role: "assistant", content: answer.content }];
}

const HISTORY_RESULT_CHARS = 2000;

function historyResult(message: string): string {
  return message.length > HISTORY_RESULT_CHARS ? `${message.slice(0, HISTORY_RESULT_CHARS)}\n[... cut in the history]` : message;
}

export async function completeWithTools(options: ToolLoopOptions): Promise<ToolLoopAnswer> {
  const messages = [...options.messages];
  const toolHistory: ToolInteraction[] = [];
  const transcript: ConversationMessage[] = [];
  // Identical calls in a row, so an edit-test cycle may rerun the same test.
  let lastSignature = "";
  let repeated = 0;
  const invalidToolCalls = new Map<string, number>();
  let compactions = 0;
  options.debug?.("toolLoop.start", { messages: messages.length, maxToolCalls: options.maxToolCalls });

  for (let toolCalls = 0; toolCalls <= options.maxToolCalls; toolCalls++) {
    if (options.signal?.aborted) {
      throw new DOMException("Cancelled", "AbortError");
    }
    const compacted = await compactMessagesIfNeeded({
      backend: options.backend,
      messages,
      maxContextTokens: options.maxContextTokens,
      compactions,
      keepTurns: options.compactKeepTurns ?? DEFAULT_COMPACT_KEEP_TURNS,
      summaryTokens: options.compactSummaryTokens ?? DEFAULT_COMPACT_SUMMARY_TOKENS,
      maxCompactions: options.maxCompactions ?? DEFAULT_MAX_COMPACTIONS,
      signal: options.signal,
    });
    if (compacted.compacted) {
      messages.splice(0, messages.length, ...compacted.messages);
      compactions = compacted.compactions;
      options.debug?.("toolLoop.compaction", compacted);
      options.progress?.({
        type: "phase",
        text: compacted.fallback
          ? `Context compacted by deterministic pruning (~${compacted.beforeTokens.toLocaleString()} -> ~${compacted.afterTokens.toLocaleString()} tokens).`
          : `Context compacted (~${compacted.beforeTokens.toLocaleString()} -> ~${compacted.afterTokens.toLocaleString()} tokens).`,
      });
    }
    const router = new DeltaRouter(options.progress);
    const completion = await completeUntilToolRequest(options, router, messages);

    const content = completion.content;
    options.debug?.("toolLoop.completion", { toolCalls, content, reasoning: completion.reasoning });
    if (completion.repeated) {
      options.debug?.("toolLoop.repetition", { toolCalls });
      messages.push({ role: "assistant", content });
      messages.push({ role: "user", content: "HACKL_TOOL_RESULT repetition error\n\nYour answer started repeating itself and was cut. Continue with the next tool call, or give the final answer." });
      reportTokenBudget(messages, options);
      continue;
    }
    const request = parseAnyToolRequest(content, options.extraTools?.names);
    if (!request) {
      if (containsToolCall(content)) {
        messages.push({ role: "assistant", content });
        const repeatedInvalid = (invalidToolCalls.get(content) ?? 0) + 1;
        invalidToolCalls.set(content, repeatedInvalid);
        options.debug?.("toolLoop.invalidToolRequest", { toolCalls, content, repeatedInvalid });
        if (toolCalls === options.maxToolCalls || repeatedInvalid > 2) {
          break;
        }
        messages.push({ role: "user", content: invalidToolResult(content) });
        reportTokenBudget(messages, options);
        continue;
      }
      router.flushAnswer();
      const split = splitReasoning(content);
      const text = split.answer || content;
      const answer = {
        content: finalContent(text, toolHistory),
        reasoning: completion.reasoning || split.reasoning || undefined,
        transcript,
      };
      options.debug?.("toolLoop.final", answer);
      return answer;
    }

    options.debug?.("toolLoop.toolRequest", { toolCalls, request });
    messages.push({ role: "assistant", content });
    const signature = toolSignature(request);
    repeated = signature === lastSignature ? repeated + 1 : 1;
    lastSignature = signature;
    if (repeated > REPEAT_LIMIT) {
      options.debug?.("toolLoop.repeatedToolRequest", { toolCalls, request, repeated });
      break;
    }
    // A third identical call in a row gets its result withheld and a hint,
    // so the model can change course; only a loop that ignores it ends the turn.
    if (repeated > 2) {
      options.debug?.("toolLoop.repeatedToolWarning", { toolCalls, request, repeated });
      messages.push({ role: "user", content: repeatedCallResult(request) });
      reportTokenBudget(messages, options);
      continue;
    }
    if (toolCalls === options.maxToolCalls) {
      options.debug?.("toolLoop.toolLimit", { toolCalls, request });
      break;
    }

    options.progress?.({ type: "phase", text: `Running tool: ${formatToolRequest(request)}` });
    const result = await runAnyTool(request, options);
    toolHistory.push({ request, result });
    options.progress?.({
      type: "tool_result",
      name: request.name,
      args: toolArgs(request),
      ok: result.ok,
      reason: result.ok ? undefined : failureReason(result.content),
    });
    options.debug?.("toolLoop.toolResult", { toolCalls, request, result });
    const resultMessage = buildToolResultMessage(request, result);
    messages.push({ role: "user", content: resultMessage, ...(result.images?.length ? { images: result.images } : {}) });
    transcript.push({ role: "assistant", content }, { role: "user", content: historyResult(resultMessage) });
    reportTokenBudget(messages, options);
  }

  return { ...await forceFinalAnswer(messages, toolHistory, options), transcript };
}

interface ToolInteraction {
  request: AnyToolRequest;
  result: ToolResult;
}

async function runAnyTool(request: AnyToolRequest, options: ToolLoopOptions): Promise<ToolResult> {
  if (isMcpToolRequest(request)) {
    if (!options.extraTools) {
      return { ok: false, content: `Unknown tool: ${request.name}.` };
    }
    return options.extraTools.run(request.name, request.args);
  }
  return options.runTool(request);
}

function formatToolRequest(request: AnyToolRequest): string {
  const args = toolArgs(request);
  return args ? `${request.name} ${args}` : request.name;
}

function toolArgs(request: AnyToolRequest): string {
  if (isMcpToolRequest(request)) {
    return "";
  }
  if ("path" in request) {
    return request.path;
  }
  if (request.name === "run_command") {
    // A chained line shows as written, not as one quoted word.
    return looksLikeShellLine([request.cmd, ...(request.args ?? [])]) ? [request.cmd, ...(request.args ?? [])].join(" ") : commandLine(request);
  }
  if (request.name === "read_skill") {
    return request.file ? `${request.skill} ${request.file}` : request.skill;
  }
  return request.query;
}

// A failed tool call is shown to the user, so the reason is its first line and
// short enough to read in one terminal line.
function failureReason(content: string): string {
  const line = content.split("\n").map((part) => part.trim()).find(Boolean) ?? "the tool returned no reason";
  return line.length > 120 ? `${line.slice(0, 117)}...` : line;
}

async function forceFinalAnswer(
  messages: ChatMessage[],
  toolHistory: ToolInteraction[],
  options: ToolLoopOptions,
): Promise<ToolLoopAnswer> {
  if (options.signal?.aborted) {
    throw new DOMException("Cancelled", "AbortError");
  }
  const nudged: ChatMessage[] = [
    ...messages,
    {
      role: "user",
      content: "Stop. Answer now in plain text. Do not output HACKL_TOOL.",
    },
  ];
  options.progress?.({ type: "phase", text: "Forcing final answer..." });
  const router = new DeltaRouter(options.progress);
  const completion = await completeUntilToolRequest(options, router, nudged);
  options.debug?.("toolLoop.forceCompletion", { content: completion.content, reasoning: completion.reasoning });

  const cleaned = stripToolCalls(completion.content);
  const split = splitReasoning(cleaned);
  const answer = split.answer || cleaned;
  const finalAnswer = {
    content: finalContent(answer, toolHistory),
    reasoning: completion.reasoning || split.reasoning || undefined,
  };
  options.debug?.("toolLoop.forceFinal", { cleaned, answer: finalAnswer });
  return finalAnswer;
}

function finalContent(answer: string, toolHistory: ToolInteraction[]): string {
  const trimmed = answer.trim();
  if (trimmed) {
    return trimmed;
  }
  const last = toolHistory.at(-1);
  if (!last) {
    return "I did not receive usable assistant text from the model.";
  }
  if (!last.result.ok) {
    return `I could not complete the request: ${last.result.content}`;
  }
  return `I ran ${formatToolRequest(last.request)}, but the model did not provide a final answer. Last tool result:\n${last.result.content}`;
}

// The forced answer must not end in a call the turn will not run, in any of
// the formats the parser reads.
function stripToolCalls(content: string): string {
  return content
    .replace(/HACKL_TOOL\s*\{[\s\S]*?\}/g, "")
    .replace(/<tool_call>[\s\S]*?(?:<\/tool_call>|$)/g, "")
    .replace(/<tool_use>[\s\S]*?(?:<\/tool_use>|$)/g, "")
    .replace(/<function=[\s\S]*?(?:<\/function>|$)/g, "")
    .trim();
}

const REPEAT_LIMIT = 4;

function repeatedCallResult(request: AnyToolRequest): string {
  return [
    `HACKL_TOOL_RESULT ${request.name} error`,
    "",
    "You made this exact call several times in a row; its result is above and will not change.",
    "Change the arguments (another line range, path or query), take the next step, or answer.",
  ].join("\n");
}

function containsToolCall(content: string): boolean {
  return /\bHACKL_TOOL\b/.test(content) || containsForeignToolCall(content);
}

function invalidToolResult(content: string): string {
  const reason = invalidToolReason(content);
  return [
    "HACKL_TOOL_RESULT invalid error",
    "",
    `${reason} Reply with one valid HACKL_TOOL JSON object only, or answer in plain text.`,
  ].join("\n");
}

function invalidToolReason(content: string): string {
  if (/\"name\"\s*:\s*\"search_files\"/.test(content) && /\"query\"\s*:\s*\"\\s*\"/.test(content)) {
    return "Invalid search_files request: query must not be empty.";
  }
  return "Invalid tool request.";
}

function toolSignature(request: AnyToolRequest): string {
  return JSON.stringify(request);
}

function reportTokenBudget(messages: ChatMessage[], options: ToolLoopOptions): void {
  if (options.maxContextTokens === undefined) {
    return;
  }
  const inputTokens = estimateChatTokens(messages);
  options.debug?.("toolLoop.context", {
    inputTokens,
    maxContextTokens: options.maxContextTokens,
    messages: messages.length,
  });
  options.progress?.({
    type: "phase",
    text: `Context ${formatTokenBudget(inputTokens, options.maxContextTokens)}`,
    inputTokens,
    maxContextTokens: options.maxContextTokens,
  });
}

async function completeUntilToolRequest(
  options: ToolLoopOptions,
  router: DeltaRouter,
  messages: ChatMessage[],
): Promise<{ content: string; reasoning?: string; repeated?: boolean }> {
  let checkedAt = 0;
  try {
    return await options.backend.complete(messages, {
      onDelta: (delta) => {
        router.handle(delta);
        const request = parseAnyToolRequest(router.answer, options.extraTools?.names);
        if (request) {
          throw new EarlyToolRequest(router.answer);
        }
        // A tool call still streaming may carry repetitive file content.
        if (router.answer.length - checkedAt >= REPEAT_CHECK_EVERY && !OPEN_TOOL_CALL.test(router.answer)) {
          checkedAt = router.answer.length;
          const cut = repetitionCut(router.answer);
          if (cut !== undefined) throw new EarlyToolRequest(router.answer.slice(0, cut), true);
        }
      },
      signal: options.signal,
    });
  } catch (error) {
    if (error instanceof EarlyToolRequest) {
      return { content: error.content, repeated: error.repeated };
    }
    throw error;
  }
}

const REPEAT_CHECK_EVERY = 256;
const OPEN_TOOL_CALL = /HACKL_TOOL|<tool_call>|<function=|<tool_use>/;
const REPEAT_TAIL = 400;

// A model stuck in a loop writes the same passage again and again until the
// output limit (Qwen4 once wrote 176k tokens in 22 minutes). When the last
// passage already appeared twice, the answer is cut after its first copy.
export function repetitionCut(text: string): number | undefined {
  if (text.length < REPEAT_TAIL * 3) return undefined;
  const tail = text.slice(-REPEAT_TAIL);
  const first = text.indexOf(tail);
  const second = text.indexOf(tail, first + 1);
  if (second < 0 || second >= text.length - REPEAT_TAIL) return undefined;
  return first + REPEAT_TAIL;
}

class EarlyToolRequest extends Error {
  constructor(readonly content: string, readonly repeated = false) {
    super("Tool request detected.");
  }
}

class DeltaRouter {
  private answerBuffer = "";
  private reasoningBuffer = "";
  private forwardedAnswer = 0;
  private forwardedReasoning = 0;

  constructor(private readonly progress: ((event: PromptProgress) => void) | undefined) {}

  get answer(): string {
    return this.answerBuffer;
  }

  handle(delta: ChatDelta): void {
    if (delta.type === "reasoning") {
      this.reasoningBuffer += delta.text;
      this.forwardReasoning();
      return;
    }

    this.answerBuffer += delta.text;
    return;
  }

  flushAnswer(): void {
    this.forwardReasoning();
    this.forwardAnswer();
  }

  private forwardAnswer(): void {
    const split = splitReasoning(this.answerBuffer);
    this.forwardText("reasoning", split.reasoning, "forwardedReasoning");
    this.forwardText("answer", split.answer, "forwardedAnswer");
  }

  private forwardReasoning(): void {
    this.forwardText("reasoning", this.reasoningBuffer, "forwardedReasoning");
  }

  private forwardText(
    channel: "answer" | "reasoning",
    text: string,
    marker: "forwardedAnswer" | "forwardedReasoning",
  ): void {
    if (!text || text.length <= this[marker]) {
      return;
    }
    const next = text.slice(this[marker]);
    this[marker] = text.length;
    this.progress?.({ type: "delta", channel, text: next });
  }
}
