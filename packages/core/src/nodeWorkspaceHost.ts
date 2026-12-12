import { readMediaFile } from "./media";
import { spawn } from "node:child_process";
import * as fs from "node:fs";
import * as fsp from "node:fs/promises";
import * as path from "node:path";
import type { CreateFileRequest, ReadFileRequest, ReplaceTextRequest, SearchFilesRequest, ToolResult } from "./tools";
import { applyTextEdits, editSummary, overwriteRefusal, textEditsOf } from "./tools";
import type { WorkspaceToolHost } from "./toolRunner";

const MAX_TOOL_FILE_BYTES = 1_000_000;
const BINARY_SAMPLE_BYTES = 8192;
const MAX_LISTING_ENTRIES = 200;
export const fileExistsMessage = (path: string): string => `File already exists: ${path}. To replace a small file whole, call create_file with "overwrite":true.`;
// Trees search_files never walks; a directory listing hides the same set.
const IGNORED_DIRECTORY_NAMES = [".git", "node_modules", "dist", "out", "build"];
const OUTSIDE_WORKSPACE = "Path is outside the current workspace or cannot be resolved.";

// "exists" separates a file that is simply not there yet from a path that
// leaves the workspace, so callers can report the right one.
type ResolvedNodePath =
  | { ok: true; path: string; exists: boolean }
  | { ok: false };

export function createNodeWorkspaceHost(root: string, spawnImpl: typeof spawn = spawn): WorkspaceToolHost {
  const workspaceRoot = realpathSync(path.resolve(root)) ?? path.resolve(root);
  return {
    root: () => workspaceRoot,
    readFile: (request, maxFileChars) => nodeReadFile(workspaceRoot, request, maxFileChars),
    searchFiles: (request) => nodeSearchFiles(workspaceRoot, request, spawnImpl),
    replaceText: (request) => nodeReplaceText(workspaceRoot, request),
    createFile: (request) => nodeCreateFile(workspaceRoot, request),
  };
}

async function nodeReadFile(root: string, request: ReadFileRequest, maxFileChars: number): Promise<ToolResult> {
  const resolved = resolveNodePath(root, request.path);
  if (!resolved.ok) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  if (!resolved.exists) {
    return { ok: false, content: `File does not exist: ${request.path}` };
  }
  const filePath = resolved.path;

  try {
    if ((await fsp.stat(filePath)).isDirectory()) {
      return await nodeListDirectory(filePath, maxFileChars);
    }
    const media = await readMediaFile(filePath, request.path, { start: request.start_line, end: request.end_line }, maxFileChars);
    if (media) return media;
    const guard = await validateTextFile(filePath);
    if (!guard.ok) return guard;
    const text = await fsp.readFile(filePath, "utf8");
    const lines = text.split(/\r?\n/);
    const source = {
      lineCount: lines.length,
      lineAt: (line: number) => ({ text: lines[line] ?? "" }),
    };
    const start = Math.max(1, request.start_line ?? 1);
    const end = Math.min(source.lineCount, Math.max(start, request.end_line ?? Math.min(start + 119, source.lineCount)));
    return { ok: true, content: readLineRange(source, start, end, maxFileChars) };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

// read_file on a directory gives read-only modes the inventory they need to
// name a real file instead of guessing one.
async function nodeListDirectory(dirPath: string, maxFileChars: number): Promise<ToolResult> {
  const entries = await fsp.readdir(dirPath, { withFileTypes: true });
  return { ok: true, content: formatDirectoryListing(entries, maxFileChars) };
}

export function formatDirectoryListing(
  entries: { name: string; isDirectory(): boolean }[],
  maxFileChars: number,
): string {
  const names = entries
    .filter((entry) => !entry.name.startsWith(".") && !IGNORED_DIRECTORY_NAMES.includes(entry.name))
    .map((entry) => (entry.isDirectory() ? `${entry.name}/` : entry.name))
    .sort((left, right) => (left < right ? -1 : left > right ? 1 : 0))
    .slice(0, MAX_LISTING_ENTRIES);
  const lines: string[] = [];
  let chars = 0;
  for (const name of names) {
    chars += name.length + 1;
    if (chars > maxFileChars) {
      break;
    }
    lines.push(name);
  }
  if (lines.length === 0) {
    return "No entries.";
  }
  const hidden = names.length - lines.length;
  if (hidden > 0) {
    lines.push(`[${hidden} more not listed]`);
  }
  return lines.join("\n");
}

async function nodeReplaceText(root: string, request: ReplaceTextRequest): Promise<ToolResult> {
  const resolved = resolveNodePath(root, request.path);
  if (!resolved.ok) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  if (!resolved.exists) {
    return { ok: false, content: `File does not exist: ${request.path}` };
  }
  const filePath = resolved.path;

  try {
    const guard = await validateTextFile(filePath);
    if (!guard.ok) return guard;
    const text = await fsp.readFile(filePath, "utf8");
    const edits = textEditsOf(request);
    const result = applyTextEdits(text, edits);
    if (!result.ok) return { ok: false, content: result.error };
    await fsp.writeFile(filePath, result.text, "utf8");
    return { ok: true, content: editSummary(request.path, result.kinds) };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function nodeSearchFiles(
  root: string,
  request: SearchFilesRequest,
  spawnImpl: typeof spawn,
): Promise<ToolResult> {
  try {
    const files = await listNodeFiles(root, request.glob, spawnImpl);
    const matcher = createSearchMatcher(request.query);
    const listOnly = request.query.trim() === "";
    const limit = request.max_results ?? 20;
    const results: string[] = [];
    for (const relative of files) {
      if (matcher(relative)) {
        results.push(`${relative}: file name match`);
      }
      if (results.length >= limit) break;
      if (listOnly) continue;
      await addNodeTextMatches(root, relative, matcher, results, limit);
      if (results.length >= limit) break;
    }
    return { ok: true, content: results.length === 0 ? "No matches." : results.join("\n") };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function listNodeFiles(root: string, glob: string | undefined, spawnImpl: typeof spawn): Promise<string[]> {
  const rg = await runRgFiles(root, glob, spawnImpl);
  if (rg) {
    return rg;
  }
  const files = await walkFiles(root);
  return files.filter((file) => matchesSimpleGlob(file, glob));
}

function runRgFiles(root: string, glob: string | undefined, spawnImpl: typeof spawn): Promise<string[] | undefined> {
  return new Promise((resolve) => {
    const args = ["--files"];
    if (glob?.trim()) {
      args.push("-g", glob.trim());
    }
    const child = spawnImpl("rg", args, { cwd: root, shell: false });
    let output = "";
    child.stdout.on("data", (chunk) => { output += chunk.toString(); });
    child.on("error", () => resolve(undefined));
    child.on("close", (code) => {
      if (code === 0) {
        resolve(output.split(/\r?\n/).filter(Boolean).slice(0, 200));
      } else {
        resolve(undefined);
      }
    });
  });
}

async function walkFiles(root: string, dir = root): Promise<string[]> {
  const entries = await fsp.readdir(dir, { withFileTypes: true });
  const files: string[] = [];
  for (const entry of entries) {
    if (IGNORED_DIRECTORY_NAMES.includes(entry.name)) {
      continue;
    }
    const fullPath = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      files.push(...await walkFiles(root, fullPath));
    } else if (entry.isFile()) {
      files.push(path.relative(root, fullPath));
    }
    if (files.length >= 200) {
      break;
    }
  }
  return files;
}

async function addNodeTextMatches(
  root: string,
  relative: string,
  matcher: (text: string) => boolean,
  results: string[],
  limit: number,
): Promise<void> {
  const resolved = resolveNodePath(root, relative);
  if (!resolved.ok || !resolved.exists) return;
  let text: string;
  try {
    const guard = await validateTextFile(resolved.path);
    if (!guard.ok) return;
    text = await fsp.readFile(resolved.path, "utf8");
  } catch {
    return;
  }
  const lines = text.split(/\r?\n/);
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (!matcher(line)) {
      continue;
    }
    results.push(`${relative}:${index + 1}: ${line.trim().slice(0, 160)}`);
    if (results.length >= limit) {
      return;
    }
  }
}

function readLineRange(linesSource: { lineCount: number; lineAt(line: number): { text: string } }, startLine: number, endLine: number, maxChars: number): string {
  const lines: string[] = [];
  let chars = 0;

  for (let line = startLine; line <= endLine; line++) {
    const text = linesSource.lineAt(line - 1).text;
    chars += text.length + 1;
    if (chars > maxChars) {
      lines.push(`[truncated after ${maxChars} characters]`);
      break;
    }
    lines.push(`${line}: ${text}`);
  }

  return lines.join("\n");
}

function resolveNodePath(root: string, requestPath: string): ResolvedNodePath {
  const candidate = path.isAbsolute(requestPath)
    ? path.normalize(requestPath)
    : path.normalize(path.join(root, requestPath));
  if (!isWithin(root, candidate)) {
    return { ok: false };
  }
  const realCandidate = realpathSync(candidate);
  if (realCandidate !== undefined) {
    return isWithin(root, realCandidate) ? { ok: true, path: realCandidate, exists: true } : { ok: false };
  }
  if (fs.existsSync(candidate)) {
    // Present but unresolvable: keep treating it as a workspace violation.
    return { ok: false };
  }
  // A new file has no realpath of its own. Anchoring on its nearest existing
  // ancestor keeps the outside-workspace check, and a symlinked ancestor with it.
  const anchor = nearestExistingAncestor(candidate);
  const realAnchor = realpathSync(anchor);
  if (!realAnchor || !isWithin(root, realAnchor)) {
    return { ok: false };
  }
  return { ok: true, path: path.join(realAnchor, path.relative(anchor, candidate)), exists: false };
}

function nearestExistingAncestor(candidate: string): string {
  let current = path.dirname(candidate);
  while (!fs.existsSync(current)) {
    const parent = path.dirname(current);
    if (parent === current) {
      return current;
    }
    current = parent;
  }
  return current;
}

function isWithin(root: string, candidate: string): boolean {
  const relative = path.relative(path.normalize(root), candidate);
  return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
}

function realpathSync(filePath: string): string | undefined {
  try {
    return fs.realpathSync.native(filePath);
  } catch {
    return undefined;
  }
}

async function nodeCreateFile(root: string, request: CreateFileRequest): Promise<ToolResult> {
  const resolved = resolveNodePath(root, request.path);
  if (!resolved.ok) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  const bytes = Buffer.byteLength(request.content, "utf8");
  if (bytes > MAX_TOOL_FILE_BYTES) {
    return { ok: false, content: `File is too large for Hackl tools (${bytes} bytes, max ${MAX_TOOL_FILE_BYTES}).` };
  }
  if (resolved.exists) {
    return request.overwrite ? nodeOverwriteFile(resolved.path, request) : { ok: false, content: fileExistsMessage(request.path) };
  }

  try {
    await fsp.mkdir(path.dirname(resolved.path), { recursive: true });
    // "wx" so a file that appeared after the check is never overwritten.
    const handle = await fsp.open(resolved.path, "wx");
    try {
      await handle.writeFile(request.content, "utf8");
    } finally {
      await handle.close();
    }
    return { ok: true, content: `Created ${request.path}.` };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function nodeOverwriteFile(filePath: string, request: CreateFileRequest): Promise<ToolResult> {
  try {
    const guard = await validateTextFile(filePath);
    if (!guard.ok) return guard;
    const refusal = overwriteRefusal(request.path, await fsp.readFile(filePath, "utf8"), request.content);
    if (refusal) return { ok: false, content: refusal };
    await fsp.writeFile(filePath, request.content, "utf8");
    return { ok: true, content: `Rewrote ${request.path}.` };
  } catch (error) {
    return { ok: false, content: error instanceof Error ? error.message : String(error) };
  }
}

async function validateTextFile(filePath: string): Promise<ToolResult> {
  const stat = await fsp.stat(filePath);
  if (!stat.isFile()) {
    return { ok: false, content: "Path is not a regular file." };
  }
  if (stat.size > MAX_TOOL_FILE_BYTES) {
    return { ok: false, content: `File is too large for Hackl tools (${stat.size} bytes, max ${MAX_TOOL_FILE_BYTES}).` };
  }
  const handle = await fsp.open(filePath, "r");
  try {
    const length = Math.min(stat.size, BINARY_SAMPLE_BYTES);
    const buffer = Buffer.alloc(length);
    const { bytesRead } = await handle.read(buffer, 0, length, 0);
    if (looksBinary(buffer.subarray(0, bytesRead))) {
      return { ok: false, content: "Binary files are not available to Hackl tools." };
    }
    return { ok: true, content: "" };
  } finally {
    await handle.close();
  }
}

function looksBinary(sample: Buffer): boolean {
  if (sample.includes(0)) {
    return true;
  }
  return sample.toString("utf8").includes("\uFFFD");
}

function matchesSimpleGlob(file: string, glob: string | undefined): boolean {
  if (!glob || glob === "**/*") {
    return true;
  }
  const pattern = globToRegExp(glob);
  return pattern.test(file);
}

function globToRegExp(glob: string): RegExp {
  let output = "";
  for (let index = 0; index < glob.length; index++) {
    const char = glob[index];
    if (char === "*") {
      if (glob[index + 1] === "*") {
        output += ".*";
        index += 1;
      } else {
        output += "[^/]*";
      }
    } else if (char === "{") {
      const end = glob.indexOf("}", index + 1);
      if (end > index) {
        output += `(${glob.slice(index + 1, end).split(",").map(escapeRegExp).join("|")})`;
        index = end;
      } else {
        output += "\\{";
      }
    } else {
      output += escapeRegExp(char);
    }
  }
  return new RegExp(`^${output}$`);
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function createSearchMatcher(query: string): (text: string) => boolean {
  const trimmed = query.trim();
  if (!trimmed) {
    return () => true;
  }
  const lower = trimmed.toLowerCase();
  const regex = searchRegex(trimmed);
  return (text) => {
    if (looksLikeEmojiSearch(trimmed) && containsEmoji(text)) {
      return true;
    }
    if (regex?.test(text)) {
      regex.lastIndex = 0;
      return true;
    }
    return text.toLowerCase().includes(lower);
  };
}

function searchRegex(query: string): RegExp | undefined {
  if (!looksLikeRegex(query)) {
    return undefined;
  }
  try {
    return new RegExp(query, "u");
  } catch {
    return undefined;
  }
}

function looksLikeRegex(query: string): boolean {
  return /[\\[\]{}()|+?^$]/.test(query);
}

function looksLikeEmojiSearch(query: string): boolean {
  return /emoji/i.test(query) || /\\u\{1F|[\p{Extended_Pictographic}\uFE0F]/u.test(query);
}

function containsEmoji(text: string): boolean {
  return /[\p{Extended_Pictographic}\uFE0F]/u.test(text);
}
