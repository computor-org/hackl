import * as vscode from "vscode";
import { bestSnippet, type Snippet } from "./fimSnippets";

// Code from other recently used files of the same language, as Copilot's
// neighboring tabs do. It is recomputed only when the active editor changes or
// a file is saved, never per keystroke: llama.cpp places it before the prefix,
// so a change would throw away the cached prompt and slow every suggestion.

const RECENT_FILES = 20;
const MAX_FILE_CHARS = 200_000;
const REFERENCE_LINES = 30;

export class NeighborContext implements vscode.Disposable {
  private recent: string[] = [];
  private snippets: Snippet[] = [];
  private forUri = "";
  private readonly subscriptions: vscode.Disposable[];

  constructor(private readonly maxFiles: () => number) {
    this.subscriptions = [
      vscode.window.onDidChangeActiveTextEditor((editor) => this.activate(editor)),
      vscode.workspace.onDidSaveTextDocument(() => this.recompute(vscode.window.activeTextEditor)),
    ];
    this.activate(vscode.window.activeTextEditor);
  }

  // The snippets for the document being completed.
  for(document: vscode.TextDocument): Snippet[] {
    return document.uri.toString() === this.forUri ? this.snippets : [];
  }

  dispose(): void {
    for (const subscription of this.subscriptions) subscription.dispose();
  }

  private activate(editor: vscode.TextEditor | undefined): void {
    if (!editor || editor.document.uri.scheme !== "file") return;
    const uri = editor.document.uri.toString();
    this.recent = [uri, ...this.recent.filter((entry) => entry !== uri)].slice(0, RECENT_FILES);
    this.recompute(editor);
  }

  private recompute(editor: vscode.TextEditor | undefined): void {
    this.snippets = [];
    this.forUri = "";
    const limit = this.maxFiles();
    if (!editor || limit <= 0) return;
    const document = editor.document;
    const cursor = editor.selection.active.line;
    const from = Math.max(0, cursor - REFERENCE_LINES);
    const reference = document.getText(new vscode.Range(from, 0, Math.min(document.lineCount, cursor + REFERENCE_LINES), 0));
    const candidates: Snippet[] = [];
    for (const uri of this.recent.slice(1)) {
      const other = vscode.workspace.textDocuments.find((open) => open.uri.toString() === uri);
      if (!other || other.languageId !== document.languageId || other.getText().length > MAX_FILE_CHARS) continue;
      const snippet = bestSnippet(vscode.workspace.asRelativePath(other.uri, false), other.getText(), reference);
      if (snippet) candidates.push(snippet);
    }
    this.snippets = candidates.sort((a, b) => b.score - a.score).slice(0, limit);
    this.forUri = document.uri.toString();
  }
}
