import * as path from "node:path";
import * as fs from "node:fs";
import * as fsp from "node:fs/promises";
import type * as vscodeTypes from "vscode";
import { getVscode } from "./vscodeShim";
import { errorKeys, newErrorsReport } from "./editDiagnostics";
import {
  createWorkspaceToolRunner as coreCreateWorkspaceToolRunner,
  createNodeWorkspaceHost,
  formatDirectoryListing,
  applyTextEdits,
  editSummary,
  locateEdit,
  overwriteRefusal,
  readMediaFile,
  textEditsOf,
  fileExistsMessage,
} from "@hackl/core";
import type {
  WorkspaceToolHost,
  WorkspaceToolOptions,
  ApprovalPrompt,
  CreateFileRequest,
  ReadFileRequest,
  ReplaceTextRequest,
  SearchFilesRequest,
  ToolRequest,
  ToolResult,
} from "@hackl/core";

export { createNodeWorkspaceHost };
export type { WorkspaceToolHost, WorkspaceToolOptions, ApprovalPrompt };

const MAX_TOOL_FILE_BYTES = 1_000_000;
const BINARY_SAMPLE_BYTES = 8192;
const OUTSIDE_WORKSPACE = "Path is outside the current workspace or cannot be resolved.";

// The tool runner lives in @hackl/core and requires an injected host. This
// VS Code wrapper defaults the host to the live VS Code workspace so existing
// call sites (and tests) that omit `workspace` keep working.
export function createWorkspaceToolRunner(
  options: Omit<WorkspaceToolOptions, "workspace"> & { workspace?: WorkspaceToolHost },
): (request: ToolRequest) => Promise<ToolResult> {
  return coreCreateWorkspaceToolRunner({
    ...options,
    workspace: options.workspace ?? createVsCodeWorkspaceHost(),
  });
}

function isWithin(root: string, candidate: string): boolean {
  const relative = path.relative(path.normalize(root), candidate);
  return relative === "" || (!relative.startsWith("..") && !path.isAbsolute(relative));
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

export function createVsCodeWorkspaceHost(): WorkspaceToolHost {
  const vscode = getVscode();
  return {
    root: () => vscode.workspace.workspaceFolders?.[0]?.uri.fsPath,
    readFile: (request, maxFileChars) => vscodeReadFile(vscode, request, maxFileChars),
    searchFiles: (request) => vscodeSearchFiles(vscode, request),
    replaceText: (request) => vscodeReplaceText(vscode, request),
    createFile: (request) => vscodeCreateFile(vscode, request),
  };
}

async function vscodeReadFile(
  vscode: typeof vscodeTypes,
  request: ReadFileRequest,
  maxFileChars: number,
): Promise<ToolResult> {
  const resolved = await resolveVsCodeUri(vscode, request.path);
  if (!resolved) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  if (!resolved.exists) {
    return { ok: false, content: `File does not exist: ${request.path}` };
  }
  const uri = resolved.uri;

  try {
    if ((await fsp.stat(uri.fsPath)).isDirectory()) {
      return await listVsCodeDirectory(uri.fsPath, maxFileChars);
    }
    const media = await readMediaFile(uri.fsPath, request.path, { start: request.start_line, end: request.end_line }, maxFileChars);
    if (media) return media;
    const guard = await validateVsCodeTextFile(uri.fsPath);
    if (!guard.ok) return guard;
    const document = await vscode.workspace.openTextDocument(uri);
    const start = Math.max(1, request.start_line ?? 1);
    const end = Math.min(document.lineCount, Math.max(start, request.end_line ?? Math.min(start + 119, document.lineCount)));
    const content = readLineRange(document, start, end, maxFileChars);
    return { ok: true, content };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function listVsCodeDirectory(dirPath: string, maxFileChars: number): Promise<ToolResult> {
  const entries = await fsp.readdir(dirPath, { withFileTypes: true });
  return { ok: true, content: formatDirectoryListing(entries, maxFileChars) };
}

async function vscodeSearchFiles(vscode: typeof vscodeTypes, request: SearchFilesRequest): Promise<ToolResult> {
  const folders = vscode.workspace.workspaceFolders ?? [];
  if (folders.length === 0) {
    return { ok: false, content: "No workspace is open." };
  }

  try {
    const limit = request.max_results ?? 20;
    const files = await vscode.workspace.findFiles(request.glob || "**/*", "**/{node_modules,.git,dist,out,build}/**", 200);
    const results: string[] = [];
    const matcher = createSearchMatcher(request.query);
    const listOnly = request.query.trim() === "";
    for (const uri of files) {
      const safeUri = await safeVsCodeFileUri(vscode, uri);
      if (!safeUri) {
        continue;
      }
      const relative = vscode.workspace.asRelativePath(safeUri.uri, false);
      if (matcher(relative)) {
        results.push(`${relative}: file name match`);
      }
      if (results.length >= limit) break;
      if (listOnly) continue;
      await addVsCodeTextMatches(vscode, safeUri.uri, matcher, results, limit);
      if (results.length >= limit) break;
    }
    return { ok: true, content: results.length === 0 ? "No matches." : results.join("\n") };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function vscodeReplaceText(vscode: typeof vscodeTypes, request: ReplaceTextRequest): Promise<ToolResult> {
  const resolved = await resolveVsCodeUri(vscode, request.path);
  if (!resolved) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  if (!resolved.exists) {
    return { ok: false, content: `File does not exist: ${request.path}` };
  }
  const uri = resolved.uri;

  try {
    const guard = await validateVsCodeTextFile(uri.fsPath);
    if (!guard.ok) return guard;
    const document = await vscode.workspace.openTextDocument(uri);
    const edits = textEditsOf(request);
    const edit = new vscode.WorkspaceEdit();
    const original = document.getText();
    const errorsBefore = errorKeys(vscode, uri);
    let kinds: Parameters<typeof editSummary>[1];
    if (edits.length === 1) {
      const found = locateEdit(original, edits[0]);
      if (!found.ok) {
        const miss = applyTextEdits(original, edits);
        return { ok: false, content: miss.ok ? "old_text did not match." : miss.error };
      }
      const { start, end, replacement, kind } = found.located;
      edit.replace(uri, new vscode.Range(document.positionAt(start), document.positionAt(end)), replacement);
      kinds = [kind];
    } else {
      // All hunks become one edit of the whole document, so one undo reverts them.
      const result = applyTextEdits(original, edits);
      if (!result.ok) return { ok: false, content: result.error };
      edit.replace(uri, new vscode.Range(document.positionAt(0), document.positionAt(original.length)), result.text);
      kinds = result.kinds;
    }
    const applied = await vscode.workspace.applyEdit(edit);
    if (!applied) {
      return { ok: false, content: "VS Code rejected the workspace edit." };
    }
    await document.save();
    return { ok: true, content: editSummary(request.path, kinds) + await newErrorsReport(vscode, uri, errorsBefore) };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

async function resolveVsCodeUri(
  vscode: typeof vscodeTypes,
  requestPath: string,
): Promise<{ uri: vscodeTypes.Uri; exists: boolean } | undefined> {
  const openDocument = findVsCodeOpenDocument(vscode, requestPath);
  if (openDocument) {
    return safeVsCodeFileUri(vscode, openDocument.uri);
  }

  const folders = vscode.workspace.workspaceFolders ?? [];
  for (const folder of folders) {
    const candidate = path.isAbsolute(requestPath)
      ? path.normalize(requestPath)
      : path.normalize(path.join(folder.uri.fsPath, requestPath));
    if (isWithin(folder.uri.fsPath, candidate)) {
      return safeVsCodeFileUri(vscode, vscode.Uri.file(candidate));
    }
  }
  return undefined;
}

async function safeVsCodeFileUri(
  vscode: typeof vscodeTypes,
  uri: vscodeTypes.Uri,
): Promise<{ uri: vscodeTypes.Uri; exists: boolean } | undefined> {
  if (uri.scheme !== "file") {
    return undefined;
  }
  const realCandidate = await realpath(uri.fsPath);
  if (realCandidate !== undefined) {
    return (await insideWorkspace(vscode, realCandidate)) ? { uri, exists: true } : undefined;
  }
  if (await exists(uri.fsPath)) {
    // Present but unresolvable: keep treating it as a workspace violation.
    return undefined;
  }
  // A new file has no realpath of its own, so anchor the check on its nearest
  // existing ancestor, which also catches a symlinked folder leaving the workspace.
  const anchor = nearestExistingAncestor(uri.fsPath);
  const realAnchor = await realpath(anchor);
  return realAnchor && (await insideWorkspace(vscode, realAnchor)) ? { uri, exists: false } : undefined;
}

// The original URI is kept for the caller so VS Code renders a workspace-
// relative path correctly on macOS, where /var is commonly a symlink to
// /private/var.
async function insideWorkspace(vscode: typeof vscodeTypes, candidate: string): Promise<boolean> {
  for (const folder of vscode.workspace.workspaceFolders ?? []) {
    const realRoot = await realpath(folder.uri.fsPath);
    if (realRoot && isWithin(realRoot, candidate)) {
      return true;
    }
  }
  return false;
}

function nearestExistingAncestor(fsPath: string): string {
  let current = path.dirname(fsPath);
  while (!fs.existsSync(current)) {
    const parent = path.dirname(current);
    if (parent === current) {
      return current;
    }
    current = parent;
  }
  return current;
}

async function exists(fsPath: string): Promise<boolean> {
  try {
    await fsp.stat(fsPath);
    return true;
  } catch {
    return false;
  }
}

async function vscodeCreateFile(vscode: typeof vscodeTypes, request: CreateFileRequest): Promise<ToolResult> {
  const resolved = await resolveVsCodeUri(vscode, request.path);
  if (!resolved) {
    return { ok: false, content: OUTSIDE_WORKSPACE };
  }
  const bytes = Buffer.byteLength(request.content, "utf8");
  if (bytes > MAX_TOOL_FILE_BYTES) {
    return { ok: false, content: `File is too large for Hackl tools (${bytes} bytes, max ${MAX_TOOL_FILE_BYTES}).` };
  }
  if (resolved.exists) {
    return request.overwrite ? vscodeOverwriteFile(vscode, resolved.uri, request) : { ok: false, content: fileExistsMessage(request.path) };
  }

  try {
    // Same workspace-edit route as replace_text so the new file lands in VS
    // Code's own undo and review stack; createFile makes the parent folders.
    const edit = new vscode.WorkspaceEdit();
    edit.createFile(resolved.uri, { contents: Buffer.from(request.content, "utf8"), overwrite: false });
    const applied = await vscode.workspace.applyEdit(edit);
    if (!applied) {
      return { ok: false, content: "VS Code rejected the workspace edit." };
    }
    return { ok: true, content: `Created ${request.path}.` };
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    return { ok: false, content: message };
  }
}

// A whole-document edit keeps the rewrite in VS Code's undo stack.
async function vscodeOverwriteFile(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri, request: CreateFileRequest): Promise<ToolResult> {
  try {
    const guard = await validateVsCodeTextFile(uri.fsPath);
    if (!guard.ok) return guard;
    const document = await vscode.workspace.openTextDocument(uri);
    const refusal = overwriteRefusal(request.path, document.getText(), request.content);
    if (refusal) return { ok: false, content: refusal };
    const errorsBefore = errorKeys(vscode, uri);
    const edit = new vscode.WorkspaceEdit();
    edit.replace(uri, new vscode.Range(document.positionAt(0), document.positionAt(document.getText().length)), request.content);
    if (!await vscode.workspace.applyEdit(edit)) return { ok: false, content: "VS Code rejected the workspace edit." };
    await document.save();
    return { ok: true, content: `Rewrote ${request.path}.${await newErrorsReport(vscode, uri, errorsBefore)}` };
  } catch (error) {
    return { ok: false, content: error instanceof Error ? error.message : String(error) };
  }
}

function findVsCodeOpenDocument(
  vscode: typeof vscodeTypes,
  requestPath: string,
): vscodeTypes.TextDocument | undefined {
  const normalized = path.normalize(requestPath);
  return vscode.workspace.textDocuments.find((document) => {
    if (document.uri.scheme !== "file") {
      return false;
    }
    return path.normalize(document.fileName) === normalized || vscode.workspace.asRelativePath(document.uri, false) === requestPath;
  });
}

async function addVsCodeTextMatches(
  vscode: typeof vscodeTypes,
  uri: vscodeTypes.Uri,
  matcher: (text: string) => boolean,
  results: string[],
  limit: number,
): Promise<void> {
  const guard = await validateVsCodeTextFile(uri.fsPath);
  if (!guard.ok) return;
  const document = await vscode.workspace.openTextDocument(uri);
  for (let index = 0; index < document.lineCount; index++) {
    const line = document.lineAt(index).text;
    if (!matcher(line)) {
      continue;
    }
    const relative = vscode.workspace.asRelativePath(uri, false);
    results.push(`${relative}:${index + 1}: ${line.trim().slice(0, 160)}`);
    if (results.length >= limit) {
      return;
    }
  }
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
  return /emoji/i.test(query) || /\\u\{1F|[\p{Extended_Pictographic}️]/u.test(query);
}

function containsEmoji(text: string): boolean {
  return /[\p{Extended_Pictographic}️]/u.test(text);
}

async function realpath(filePath: string): Promise<string | undefined> {
  try {
    return await fsp.realpath(filePath);
  } catch {
    return undefined;
  }
}

async function validateVsCodeTextFile(filePath: string): Promise<ToolResult> {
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
  return sample.toString("utf8").includes("�");
}
