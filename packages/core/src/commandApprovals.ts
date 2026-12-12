import { configPath } from "./engine/paths";
import { readJsonFile, writeJsonFileAtomic } from "./jsonStore";

// How far an approval for a command prefix ("git push", "python") reaches.
export type ApprovalScope = "once" | "session" | "always";
export const APPROVAL_SCOPES: ApprovalScope[] = ["once", "session", "always"];

// A plain boolean is an answer for this one run.
export type ApprovalAnswer = boolean | { approved: boolean; scope?: ApprovalScope };

export function normalizeApproval(answer: ApprovalAnswer | undefined): { approved: boolean; scope: ApprovalScope } {
  if (typeof answer === "boolean" || answer === undefined) return { approved: answer === true, scope: "once" };
  const scope = answer.scope && APPROVAL_SCOPES.includes(answer.scope) ? answer.scope : "once";
  return { approved: answer.approved === true, scope };
}

// Session approvals live as long as the process: a CLI REPL, a VS Code window
// or a server.
const sessionAllowed = new Set<string>();

export function allowForSession(prefix: string): void {
  sessionAllowed.add(prefix);
}

export function clearSessionApprovals(): void {
  sessionAllowed.clear();
}

// Persistent approvals sit in the user's global config (commands.allow), never
// in a project file, so a repository cannot pre-approve its own commands.
export function loadAllowedCommands(env: NodeJS.ProcessEnv = process.env): string[] {
  const file = readJsonFile<{ commands?: { allow?: unknown } }>(configPath(env));
  const allow = file?.commands?.allow;
  return Array.isArray(allow) ? allow.filter((item): item is string => typeof item === "string" && item.trim() !== "") : [];
}

export function persistAllowedCommand(prefix: string, env: NodeJS.ProcessEnv = process.env): void {
  const file = configPath(env);
  const full = readJsonFile<Record<string, unknown>>(file) ?? {};
  const commands = (full.commands && typeof full.commands === "object" ? full.commands : {}) as Record<string, unknown>;
  const allow = new Set(loadAllowedCommands(env));
  allow.add(prefix);
  writeJsonFileAtomic(file, { ...full, commands: { ...commands, allow: [...allow].sort() } });
}

export function allowedCommandPrefixes(env: NodeJS.ProcessEnv = process.env): Set<string> {
  return new Set([...loadAllowedCommands(env), ...sessionAllowed]);
}
