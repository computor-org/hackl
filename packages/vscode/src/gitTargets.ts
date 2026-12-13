import * as vscode from "vscode";
import type { HacklTarget } from "./basket";

export type GitTargetResult = HacklTarget | { error: string };

export interface GitTargets {
  staged(): Promise<GitTargetResult>;
  lastCommit(): Promise<GitTargetResult>;
}

type Call = (method: string, params: Record<string, unknown>) => Promise<unknown>;

// The binary builds the staged and last-commit targets, so the CLI's
// --staged and the editor review the same diff.
export function gitTargets(call: Call): GitTargets {
  const build = async (kind: "staged" | "commit"): Promise<GitTargetResult> => {
    const cwd = vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
    if (!cwd) return { error: "No workspace folder open." };
    try {
      return await call("_hackl/targets", { cwd, kind }) as GitTargetResult;
    } catch (error) {
      return { error: error instanceof Error ? error.message : String(error) };
    }
  };
  return { staged: () => build("staged"), lastCommit: () => build("commit") };
}
