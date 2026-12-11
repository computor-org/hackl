import * as os from "node:os";
import * as path from "node:path";
import { configPath } from "./engine/paths";
import { readJsonFile } from "./jsonStore";

// Workspaces under a private path never go to a remote model (Codex, a hosted
// gateway); local models may still read them. The list comes from the user's
// own settings only, so a repository cannot exempt itself.

export function expandHome(entry: string, home = os.homedir()): string {
  return entry === "~" ? home : entry.startsWith("~/") ? path.join(home, entry.slice(2)) : entry;
}

export function parsePrivatePaths(value: unknown, home = os.homedir()): string[] {
  if (!Array.isArray(value)) return [];
  return value
    .filter((item): item is string => typeof item === "string" && item.trim() !== "")
    .map((item) => path.resolve(expandHome(item.trim(), home)));
}

export function loadPrivatePaths(env: NodeJS.ProcessEnv = process.env): string[] {
  return parsePrivatePaths(readJsonFile<{ privatePaths?: unknown }>(configPath(env))?.privatePaths);
}

export function privatePathFor(root: string | undefined, privatePaths: readonly string[]): string | undefined {
  if (!root) return undefined;
  const resolved = path.resolve(root);
  return privatePaths.find((entry) => {
    const relative = path.relative(entry, resolved);
    return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
  });
}

export function privateWorkspaceRefusal(root: string, privatePath: string): string {
  return `This workspace (${root}) is under the private path ${privatePath}, and the selected model is remote. `
    + "Hackl does not send private folders to remote models. Use a local model, or remove the path from privatePaths.";
}
