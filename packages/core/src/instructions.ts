import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { configDir } from "./engine/paths";

// Instruction files the model follows: the user's own, valid in every project,
// then the project's from the repository root down to the workspace folder,
// nearer ones last so they win. Codex and Claude Code read the same files.

export interface InstructionFile {
  // Shown to the model, so it knows which file says what.
  label: string;
  text: string;
}

const PROJECT_FILES = ["AGENTS.md", "CLAUDE.md"];
const USER_CHARS = 16_000;
const TOTAL_CHARS = 32_000;

// The first that exists. ~/.codex and ~/.claude hold the file other agents
// read, so one instruction file serves all of them.
export function userInstructionCandidates(env: NodeJS.ProcessEnv = process.env, home = os.homedir()): string[] {
  return [
    path.join(configDir(env), "AGENTS.md"),
    path.join(home, ".codex", "AGENTS.md"),
    path.join(home, ".claude", "CLAUDE.md"),
  ];
}

export function readInstructions(root: string | undefined, env: NodeJS.ProcessEnv = process.env, home = os.homedir()): InstructionFile[] {
  const files: InstructionFile[] = [];
  const user = userInstructionCandidates(env, home).find(isFile);
  if (user) files.push({ label: `your instructions (${tildePath(user, home)})`, text: cut(read(user), USER_CHARS, user) });
  if (root) {
    for (const dir of projectDirs(root)) {
      const name = PROJECT_FILES.find((file) => isFile(path.join(dir, file)));
      if (!name) continue;
      const file = path.join(dir, name);
      const label = path.relative(root, file) || name;
      files.push({ label: `project instructions (${label.startsWith("..") ? file : label})`, text: read(file) });
    }
  }
  return withinBudget(files);
}

// From the enclosing Git repository's root down to the workspace folder; just
// the folder when it is not inside a repository.
function projectDirs(root: string): string[] {
  const dirs: string[] = [];
  for (let dir = path.resolve(root); ; dir = path.dirname(dir)) {
    dirs.unshift(dir);
    if (fs.existsSync(path.join(dir, ".git"))) return dirs;
    if (path.dirname(dir) === dir) return [path.resolve(root)];
  }
}

// The project files nearest the workspace are kept whole; earlier ones are cut.
function withinBudget(files: InstructionFile[]): InstructionFile[] {
  let left = TOTAL_CHARS;
  const kept: InstructionFile[] = [];
  for (const file of [...files].reverse()) {
    if (left <= 0) break;
    const text = cut(file.text, left, file.label);
    left -= text.length;
    kept.unshift({ ...file, text });
  }
  return kept;
}

function cut(text: string, max: number, name: string): string {
  const trimmed = text.trim();
  return trimmed.length > max ? `${trimmed.slice(0, max)}\n[... ${name} cut at ${max} characters]` : trimmed;
}

function read(file: string): string {
  try {
    return fs.readFileSync(file, "utf8");
  } catch {
    return "";
  }
}

function isFile(file: string): boolean {
  try {
    return fs.statSync(file).isFile();
  } catch {
    return false;
  }
}

function tildePath(file: string, home: string): string {
  return file.startsWith(home + path.sep) ? `~${file.slice(home.length)}` : file;
}
