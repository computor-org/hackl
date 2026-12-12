import { spawn } from "node:child_process";
import * as crypto from "node:crypto";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { stateDir } from "./engine/paths";

// Undo for agent turns. Before a turn first changes the workspace, its files
// are recorded as a tree in a separate Git directory under Hackl's state. The
// user's own repository, index and history are never touched, and folders
// without Git work the same way. Files the workspace's .gitignore excludes are
// not recorded and not restored.

const MAX_CHECKPOINTS = 50;
// A huge folder without .gitignore (a home directory) would take minutes to
// record; such a turn gets no checkpoint instead of a stall.
const GIT_TIMEOUT_MS = 15_000;

interface Checkpoint {
  tree: string;
  createdAt: string;
  prompt: string;
}

export interface CheckpointStore {
  // Records the workspace before the current turn's first change. Later calls
  // in the same turn do nothing.
  beforeChange(): Promise<void>;
}

function storeDir(root: string, env: NodeJS.ProcessEnv): string {
  const id = crypto.createHash("sha256").update(path.resolve(root)).digest("hex").slice(0, 16);
  return path.join(stateDir(env), "checkpoints", id);
}

function git(root: string, dir: string, args: string[], input?: string): Promise<{ code: number; out: string }> {
  return new Promise((resolve) => {
    const child = spawn("git", ["-c", "core.autocrlf=false", "-c", "core.safecrlf=false", ...args], {
      cwd: root,
      env: { ...process.env, GIT_DIR: path.join(dir, "git"), GIT_WORK_TREE: root, GIT_INDEX_FILE: path.join(dir, "index") },
    });
    let out = "";
    child.stdout.on("data", (chunk) => { out += chunk; });
    child.stderr.on("data", (chunk) => { out += chunk; });
    const timer = setTimeout(() => child.kill(), GIT_TIMEOUT_MS);
    child.on("error", () => { clearTimeout(timer); resolve({ code: -1, out }); });
    child.on("close", (code) => { clearTimeout(timer); resolve({ code: code ?? -1, out: out.trim() }); });
    if (input !== undefined) child.stdin.end(input);
  });
}

function readLog(dir: string): Checkpoint[] {
  try {
    const parsed = JSON.parse(fs.readFileSync(path.join(dir, "log.json"), "utf8"));
    return Array.isArray(parsed) ? parsed : [];
  } catch {
    return [];
  }
}

function writeLog(dir: string, log: Checkpoint[]): void {
  fs.writeFileSync(path.join(dir, "log.json"), JSON.stringify(log.slice(-MAX_CHECKPOINTS)));
}

async function snapshot(root: string, dir: string): Promise<string | undefined> {
  if (!fs.existsSync(path.join(dir, "git"))) {
    fs.mkdirSync(dir, { recursive: true });
    // GIT_DIR from the environment names the new repository.
    if ((await git(root, dir, ["init", "-q"])).code !== 0) return undefined;
  }
  if ((await git(root, dir, ["add", "-A", "--", "."])).code !== 0) return undefined;
  const tree = await git(root, dir, ["write-tree"]);
  return tree.code === 0 ? tree.out : undefined;
}

export function createCheckpointStore(root: string | undefined, prompt: string, env: NodeJS.ProcessEnv = process.env): CheckpointStore {
  let taken: Promise<void> | undefined;
  return {
    beforeChange() {
      if (!root || path.resolve(root) === path.parse(path.resolve(root)).root || path.resolve(root) === path.resolve(os.homedir())) return Promise.resolve();
      taken ??= (async () => {
        const dir = storeDir(root, env);
        const tree = await snapshot(root, dir);
        if (!tree) return;
        writeLog(dir, [...readLog(dir), { tree, createdAt: new Date().toISOString(), prompt: prompt.slice(0, 120) }]);
      })();
      return taken;
    },
  };
}

export interface UndoResult {
  ok: boolean;
  message: string;
}

// Puts the workspace back to where it was before the last recorded turn:
// changed files get their old content, files the turn created are removed.
export async function undoLastTurn(root: string, env: NodeJS.ProcessEnv = process.env): Promise<UndoResult> {
  const dir = storeDir(root, env);
  const log = readLog(dir);
  const last = log.at(-1);
  if (!last) return { ok: false, message: "Nothing to undo: no agent turn has changed this workspace yet." };
  if ((await git(root, dir, ["add", "-A", "--", "."])).code !== 0) return { ok: false, message: "Could not read the workspace state." };
  const added = await git(root, dir, ["diff", "--cached", "--name-only", "--diff-filter=A", "-z", last.tree]);
  const changed = await git(root, dir, ["diff", "--cached", "--name-only", "-z", last.tree]);
  for (const file of added.out.split("\0").filter(Boolean)) {
    fs.rmSync(path.join(root, file), { force: true });
  }
  if ((await git(root, dir, ["read-tree", last.tree])).code !== 0) return { ok: false, message: "The checkpoint is missing." };
  const checkout = await git(root, dir, ["checkout-index", "-a", "-f"]);
  if (checkout.code !== 0) return { ok: false, message: `Restoring files failed: ${checkout.out}` };
  writeLog(dir, log.slice(0, -1));
  const files = changed.out.split("\0").filter(Boolean);
  return {
    ok: true,
    message: files.length
      ? `Undid the turn "${last.prompt}": restored ${files.length} file${files.length === 1 ? "" : "s"} (${files.slice(0, 5).join(", ")}${files.length > 5 ? ", ..." : ""}).`
      : `The turn "${last.prompt}" left no file changes to undo.`,
  };
}
