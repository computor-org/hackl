import * as path from "node:path";
import * as fs from "node:fs";
import * as os from "node:os";
import * as readline from "node:readline";
import type { ConversationMessage, PromptMode } from "@hackl/core";
import { EngineSessionLease, isTurnStart, runLeasedEngineHost, undoLastTurn } from "@hackl/core";
import { parseArgs, ArgError, CliArgs } from "./argparse";
import { loadCliConfig } from "./config";
import { createApprover } from "./approval";
import { createAgentContext, runTurn, AgentContext } from "./agent";
import { Renderer, ReportedError, statusLine } from "./render";
import { runModelsCommand } from "./engineCli";
import { runServeCommand } from "./serve";
import { HELP } from "./help";
import { describeSession, listSessions, loadSession, newSession, saveSession, type CliSession } from "./sessions";

const VERSION = "0.8.1";

async function main(): Promise<void> {
  if (process.argv[2] === "__engine-host") {
    await runLeasedEngineHost();
    return;
  }
  let args: CliArgs;
  try {
    args = parseArgs(process.argv.slice(2));
  } catch (error) {
    if (error instanceof ArgError) {
      process.stderr.write(`hackl: ${error.message}\n`);
      process.exit(2);
    }
    throw error;
  }

  if (args.help) {
    process.stdout.write(HELP);
    return;
  }
  if (args.version) {
    process.stdout.write(`${VERSION}\n`);
    return;
  }

  // The engine host is a child process, so the choice travels through the environment.
  if (args.runtime) process.env.HACKL_RUNTIME = args.runtime;
  if (args.workflow) process.env.HACKL_WORKFLOW = args.workflow;
  if (args.command === "serve") {
    process.exit(await runServeCommand(args));
  }
  if (args.command === "models") {
    process.exit(await runModelsCommand(args.modelsRemove, args.modelsInstall, args.yes));
  }

  const cwd = args.cwd ? path.resolve(args.cwd) : process.cwd();
  const config = loadCliConfig({ args, cwd });
  const lease = !args.codex && !config.endpointConfigured
    ? await EngineSessionLease.acquire({
        kind: "cli",
        hostCommand: {
          command: process.execPath,
          args: [__filename, "__engine-host"],
          options: { env: process.env },
        },
        log: (text) => process.stderr.write(`${text}\n`),
      })
    : undefined;

  const piped = !process.stdin.isTTY;
  const stdinPrompt = piped && !args.prompt ? (await readStdin()).trim() : "";
  const oneShotPrompt = args.prompt ?? (stdinPrompt || undefined);
  const interactive = !oneShotPrompt && !args.json && process.stdin.isTTY && args.command !== "review";

  const color = !args.noColor && Boolean(process.stdout.isTTY) && !args.json;
  const rl = interactive || (process.stdin.isTTY && !args.json)
    ? readline.createInterface({ input: process.stdin, output: process.stdout })
    : undefined;

  const approver = createApprover({
    autoApprove: args.yes,
    ask: rl ? async (text) => (await question(rl, text)) ?? "" : undefined,
  });

  let ctx: AgentContext;
  try {
    ctx = await createAgentContext({ config, args, cwd, requestApproval: approver });
  } catch (error) {
    process.stderr.write(`hackl: ${(error as Error).message}\n`);
    await lease?.release();
    rl?.close();
    process.exit(1);
    return;
  }

  try {
    const session = pickSession(args, cwd, ctx.model);
    if (!session) return;
    const persist = config.persistSessions && args.command !== "review";
    const save = (): void => { if (persist) saveSession(session); };
    if (interactive && rl) {
      await runRepl(ctx, rl, args, color, session, save);
    } else {
      await runOneShot(ctx, args, color, reviewOrPrompt(args, oneShotPrompt), session, save);
    }
    if (persist && session.history.length && !args.json) {
      process.stderr.write(`session ${session.id} (hackl --resume ${session.id})\n`);
    }
  } finally {
    ctx.deps.backend.dispose?.();
    await ctx.mcp?.close();
    await lease?.release();
    rl?.close();
  }
}

function reviewOrPrompt(args: CliArgs, oneShotPrompt: string | undefined): string {
  if (args.command === "review") {
    return oneShotPrompt
      ? `Review the changes. ${oneShotPrompt}`
      : "Review the changes for bugs, regressions, and risky edits. Anchor each finding to a file and line.";
  }
  return oneShotPrompt ?? "";
}

// --resume without an id lists this folder's sessions and returns undefined.
function pickSession(args: CliArgs, cwd: string, model: string): CliSession | undefined {
  if (args.resume === "") {
    const sessions = listSessions(cwd);
    process.stdout.write(sessions.length ? `${sessions.map(describeSession).join("\n")}\n` : "No saved sessions for this folder.\n");
    return undefined;
  }
  if (args.resume) {
    const session = loadSession(args.resume);
    if (!session) throw new Error(`no saved session ${args.resume}`);
    return session;
  }
  if (args.continueSession) {
    const latest = listSessions(cwd)[0];
    if (latest) return latest;
    process.stderr.write("hackl: no saved session for this folder, starting a new one.\n");
  }
  return newSession(cwd, args.mode, model);
}

async function runOneShot(ctx: AgentContext, args: CliArgs, color: boolean, prompt: string, session: CliSession, save: () => void): Promise<void> {
  if (!prompt) {
    process.stderr.write("hackl: no prompt. Pass a prompt, pipe stdin, or run interactively.\n");
    process.exit(2);
  }
  const renderer = new Renderer({ json: args.json, color, thinking: args.thinking });
  const review = args.command === "review";
  if (args.mode === "yolo" && !review && !args.json) process.stderr.write(yoloWarning());
  const answer = await runTurn(ctx, {
    prompt,
    mode: review ? "work" : args.mode,
    history: session.history,
    renderer,
    staged: args.staged,
    commit: args.commit,
    createAnnotations: review,
  });
  session.history.push({ role: "user", content: prompt }, ...answer);
  save();
}

async function runRepl(ctx: AgentContext, rl: readline.Interface, args: CliArgs, color: boolean, session: CliSession, save: () => void): Promise<void> {
  let mode: PromptMode = args.mode;
  const history: ConversationMessage[] = session.history;
  if (history.length) process.stdout.write(`Resumed session ${session.id} with ${history.filter(isTurnStart).length} earlier turns.\n`);
  process.stdout.write(`${statusLine(mode, ctx.model, color)}  endpoint ${ctx.endpoint}\n`);
  process.stdout.write("Type a prompt, or /help. Ctrl+D to exit.\n");
  if (mode === "yolo") process.stdout.write(yoloWarning());

  const ask = (): Promise<string | undefined> => question(rl, "> ");
  for (;;) {
    const input = await ask();
    if (input === undefined) break;
    const line = input.trim();
    if (line === "") continue;
    if (line.startsWith("/")) {
      const done = await handleSlash(line, ctx, color, { get: () => mode, set: (m) => { mode = m; }, history });
      if (done === "quit") break;
      continue;
    }
    const renderer = new Renderer({ json: false, color, thinking: args.thinking });
    history.push({ role: "user", content: line });
    try {
      const answer = await runTurn(ctx, { prompt: line, mode, history: history.slice(0, -1), renderer, staged: args.staged });
      history.push(...answer);
      save();
    } catch (error) {
      if (!(error instanceof ReportedError)) {
        process.stderr.write(`error: ${error instanceof Error ? error.message : String(error)}\n`);
      }
    }
  }
}

async function handleSlash(
  line: string,
  ctx: AgentContext,
  color: boolean,
  state: { get: () => PromptMode; set: (m: PromptMode) => void; history: ConversationMessage[] },
): Promise<"quit" | "ok"> {
  const [cmd, ...rest] = line.slice(1).split(/\s+/);
  const arg = rest.join(" ").trim();
  switch (cmd) {
    case "quit":
    case "exit":
      return "quit";
    case "help":
      process.stdout.write(REPL_HELP);
      return "ok";
    case "clear":
      state.history.length = 0;
      process.stdout.write("context cleared\n");
      return "ok";
    case "mode":
      if (["ask", "edit", "work", "agent", "yolo"].includes(arg)) {
        state.set(arg as PromptMode);
        process.stdout.write(`mode: ${arg}\n`);
        if (arg === "yolo") process.stdout.write(yoloWarning());
      } else {
        process.stdout.write(`mode: ${state.get()} (use /mode ask|edit|work|agent|yolo)\n`);
      }
      return "ok";
    case "undo": {
      const result = await undoLastTurn(ctx.cwd);
      process.stdout.write(`${result.message}\n`);
      return "ok";
    }
    case "model":
      process.stdout.write(`model: ${ctx.model} (change with --model and restart)\n`);
      return "ok";
    case "mcp": {
      const status = ctx.mcp?.status() ?? [];
      if (!status.length) {
        process.stdout.write("mcp: no servers configured\n");
      } else {
        for (const server of status) {
          const detail = server.state === "failed" ? ` (${server.error ?? "error"})` : ` ${server.toolCount} tools`;
          process.stdout.write(`mcp: ${server.name} [${server.state}]${detail}\n`);
        }
      }
      return "ok";
    }
    default:
      process.stdout.write(`unknown command: /${cmd}\n`);
      return "ok";
  }
}

function yoloWarning(): string {
  return "WARNING: yolo mode is active. Hackl will run any command with no policy "
    + "and no approval prompts. You are responsible for what happens. Use a clean "
    + "branch or a sandbox.\n";
}

function readStdin(): Promise<string> {
  return new Promise((resolve) => {
    let data = "";
    process.stdin.setEncoding("utf8");
    process.stdin.on("data", (chunk) => { data += chunk; });
    process.stdin.on("end", () => resolve(data));
  });
}

const REPL_HELP = `commands:
  /mode ask|edit|work|agent|yolo  change tool permissions (yolo runs any command)
  /model                      show the model fixed for this session
  /mcp                        show MCP server status
  /clear                      clear conversation context
  /undo                       restore the files the last agent turn changed
  /help                       this help
  /quit                       exit
mention files with @path or @path:start-end.
`;

main().catch((error) => {
  // Turn failures are printed by the Renderer; this handler only covers the rest
  // and always keeps the non-zero exit code.
  if (!(error instanceof ReportedError)) {
    process.stderr.write(`hackl: ${error instanceof Error ? error.message : String(error)}\n`);
  }
  process.exit(1);
});

// Ctrl+D closes readline without answering the pending question. Resolving it
// with undefined lets the caller's cleanup (lease release, resume hint) run.
function question(rl: readline.Interface, text: string): Promise<string | undefined> {
  return new Promise((resolve) => {
    if ((rl as readline.Interface & { closed?: boolean }).closed) return resolve(undefined);
    const onClose = (): void => resolve(undefined);
    rl.once("close", onClose);
    rl.question(text, (answer) => { rl.off("close", onClose); resolve(answer); });
  });
}
