import {
  resolveChatTarget,
  resolveEffectiveContextTokens,
  buildBackend,
  createNodeWorkspaceHost,
  createMcpManager,
  runHacklPrompt,
  detectVision,
  requiresNonLocalEndpointApproval,
  detectCodex,
  pickAvailableModel,
  historyMessages,
} from "@hackl/core";
import type {
  HacklConfig,
  McpManager,
  McpServerConfig,
  SessionDeps,
  PromptMode,
  ConversationMessage,
  ApprovalRequest,
  ApprovalAnswer,
  DebugLog,
} from "@hackl/core";
import type { CliArgs } from "./argparse";
import { gatherContext } from "./context";
import { Renderer, ReportedError } from "./render";

export interface AgentContext {
  deps: SessionDeps;
  config: HacklConfig;
  model: string;
  endpoint: string;
  mcp?: McpManager;
  cwd: string;
}

export interface CreateAgentInput {
  config: HacklConfig;
  args: CliArgs;
  cwd: string;
  requestApproval: (request: ApprovalRequest) => Promise<ApprovalAnswer>;
}

export async function createAgentContext(input: CreateAgentInput): Promise<AgentContext> {
  const { config, args, cwd } = input;
  const debug: DebugLog | undefined = config.debug
    ? (event, data) => process.stderr.write(`[hackl] ${event} ${data === undefined ? "" : safeJson(data)}\n`)
    : undefined;

  // Without an explicit model, Codex gets one it offers, never the local
  // endpoint's placeholder name.
  const codexModel = args.codex
    ? config.codexModel || config.model || pickAvailableModel((await detectCodex({ command: config.codexCommand })).models) || ""
    : "";
  // Codex needs no local server: looking one up would wait for a local model
  // named like the Codex model, or start the managed engine.
  const target = args.codex
    ? { endpoint: "codex", model: codexModel }
    : await resolveChatTarget({
      endpoint: config.endpoint || undefined,
      endpointConfigured: config.endpointConfigured,
      preferredModel: config.model || undefined,
      apiKey: config.apiKey || undefined,
    });
  const backend = args.codex
    ? buildBackend({
        choice: { kind: "codex", model: codexModel },
        codexCommand: config.codexCommand,
        cwd,
      })
    : buildBackend({
        choice: { kind: "local", model: target.model, endpoint: target.endpoint },
        enableThinking: config.enableThinking,
        reasoningBudget: config.reasoningBudget,
        apiKey: config.apiKey || undefined,
      });

  // A live server context is authoritative. The configured value is only a
  // fallback for endpoints that do not expose their effective context.
  let maxContextTokens = config.maxContextTokens;
  if (!args.codex) {
    maxContextTokens = await resolveEffectiveContextTokens(
      target.endpoint,
      maxContextTokens,
      fetch,
      target.model,
    );
  }

  let mcp: McpManager | undefined;
  const servers = selectServers(config.mcp, args.mcpFilter);
  if (Object.keys(servers).length > 0) {
    mcp = createMcpManager({ debug });
    await mcp.connectAll(servers);
  }

  const deps: SessionDeps = {
    backend,
    workspace: createNodeWorkspaceHost(cwd),
    config: {
      maxToolFileChars: config.maxToolFileChars,
      maxContextTokens,
      sandbox: config.sandbox,
      remoteBackend: Boolean(args.codex) || requiresNonLocalEndpointApproval(target.endpoint),
      privatePaths: config.privatePaths,
      vision: args.codex ? undefined : await detectVision(target.endpoint, target.model),
    },
    mcp,
    requestApproval: input.requestApproval,
    debug,
  };

  return { deps, config, model: target.model, endpoint: target.endpoint, mcp, cwd };
}

export interface RunTurnInput {
  prompt: string;
  mode: PromptMode;
  history: ConversationMessage[];
  renderer: Renderer;
  staged?: boolean;
  commit?: string;
  createAnnotations?: boolean;
  signal?: AbortSignal;
}

// Returns the messages the turn adds to the history after the prompt.
export async function runTurn(ctx: AgentContext, input: RunTurnInput): Promise<ConversationMessage[]> {
  const { contextText, targets, images } = gatherContext({
    cwd: ctx.cwd,
    prompt: input.prompt,
    staged: input.staged,
    commit: input.commit,
  });

  const answer = await runHacklPrompt(
    ctx.deps,
    {
      prompt: input.prompt,
      contextText,
      mode: input.mode,
      targets,
      history: input.history,
      createAnnotations: input.createAnnotations,
      maxToolCalls: ctx.config.maxToolCalls,
      signal: input.signal,
      images,
    },
    (event) => input.renderer.handle(event),
  ).catch((error: unknown) => {
    // The error event reached the terminal already; say it once.
    throw input.renderer.errorShown ? new ReportedError(error) : error;
  });
  return historyMessages(answer);
}

function selectServers(
  all: Record<string, McpServerConfig>,
  filter?: string[],
): Record<string, McpServerConfig> {
  const entries = Object.entries(all ?? {}).filter(([, config]) => config.enabled !== false);
  if (!filter || filter.length === 0) {
    return Object.fromEntries(entries);
  }
  const allow = new Set(filter);
  return Object.fromEntries(entries.filter(([name]) => allow.has(name)));
}

function safeJson(value: unknown): string {
  try {
    return JSON.stringify(value);
  } catch {
    return String(value);
  }
}
