import * as crypto from "node:crypto";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { isTurnStart } from "@hackl/core";
import type { ConversationMessage, PromptMode } from "@hackl/core";

// A CLI conversation, saved after every turn so `--continue` and `--resume`
// can pick it up in a later process.
export interface CliSession {
  id: string;
  cwd: string;
  createdAt: string;
  updatedAt: string;
  mode: PromptMode;
  model: string;
  history: ConversationMessage[];
}

export function sessionsDir(env: NodeJS.ProcessEnv = process.env): string {
  const state = env.XDG_STATE_HOME?.trim() || path.join(os.homedir(), ".local", "state");
  return path.join(state, "hackl", "sessions");
}

export function newSession(cwd: string, mode: PromptMode, model: string): CliSession {
  const date = new Date();
  const now = date.toISOString();
  const day = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
  return { id: `${day}-${crypto.randomBytes(3).toString("hex")}`, cwd, createdAt: now, updatedAt: now, mode, model, history: [] };
}

export function saveSession(session: CliSession, env: NodeJS.ProcessEnv = process.env): void {
  const dir = sessionsDir(env);
  fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
  session.updatedAt = new Date().toISOString();
  const file = path.join(dir, `${session.id}.json`);
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(session), { mode: 0o600 });
  fs.renameSync(tmp, file);
}

export function listSessions(cwd: string | undefined, env: NodeJS.ProcessEnv = process.env): CliSession[] {
  let names: string[];
  try { names = fs.readdirSync(sessionsDir(env)).filter((name) => name.endsWith(".json")); } catch { return []; }
  const sessions: CliSession[] = [];
  for (const name of names) {
    const session = readSession(path.join(sessionsDir(env), name));
    if (session && (!cwd || path.resolve(session.cwd) === path.resolve(cwd))) sessions.push(session);
  }
  return sessions.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt));
}

export function loadSession(id: string, env: NodeJS.ProcessEnv = process.env): CliSession | undefined {
  if (!/^[\w.-]+$/.test(id)) return undefined;
  return readSession(path.join(sessionsDir(env), `${id}.json`));
}

function readSession(file: string): CliSession | undefined {
  try {
    const data = JSON.parse(fs.readFileSync(file, "utf8")) as CliSession;
    return typeof data.id === "string" && Array.isArray(data.history) ? data : undefined;
  } catch {
    return undefined;
  }
}

export function describeSession(session: CliSession): string {
  const first = session.history.find((entry) => entry.role === "user")?.content ?? "";
  const turns = session.history.filter(isTurnStart).length;
  return `${session.id}  ${session.updatedAt.slice(0, 16).replace("T", " ")}  ${turns} turn${turns === 1 ? "" : "s"}  ${first.replace(/\s+/g, " ").slice(0, 60)}`;
}
