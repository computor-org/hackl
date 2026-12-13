import type * as vscodeTypes from "vscode";
import { getVscode } from "./vscodeShim";

export interface ContextDocument {
  fileName: string;
  path: string;
  languageId: string;
  isActive: boolean;
  cursorLine?: number;
  cursorCharacter?: number;
  selection?: ContextSelection;
  selectionText?: string;
}

export interface ContextSelection {
  startLine: number;
  startCharacter: number;
  endLine: number;
  endCharacter: number;
}

export function collectEditorContext(): ContextDocument[] {
  const vscode = getVscode();
  const activeEditor = vscode.window.activeTextEditor;
  const seen = new Set<string>();
  const documents: ContextDocument[] = [];

  if (activeEditor && !activeEditor.document.isUntitled) {
    addDocument(documents, seen, toContextDocument(vscode, activeEditor, true));
  }

  for (const editor of vscode.window.visibleTextEditors) {
    if (!editor.document.isUntitled) {
      addDocument(documents, seen, toContextDocument(vscode, editor, editor === activeEditor));
    }
  }

  for (const document of vscode.workspace.textDocuments) {
    if (!document.isUntitled && document.uri.scheme === "file") {
      addDocument(documents, seen, {
        fileName: document.fileName,
        path: editorPath(vscode, document.uri, document.fileName),
        languageId: document.languageId,
        isActive: activeEditor?.document.uri.toString() === document.uri.toString(),
      });
    }
  }

  return documents;
}

function addDocument(documents: ContextDocument[], seen: Set<string>, document: ContextDocument): void {
  if (seen.has(document.fileName)) {
    return;
  }
  seen.add(document.fileName);
  documents.push(document);
}

function toContextDocument(
  vscode: typeof vscodeTypes,
  editor: vscodeTypes.TextEditor,
  isActive: boolean,
): ContextDocument {
  const hasSelection = !editor.selection.isEmpty;
  const selection = hasSelection ? {
    startLine: editor.selection.start.line + 1,
    startCharacter: editor.selection.start.character + 1,
    endLine: editor.selection.end.line + 1,
    endCharacter: editor.selection.end.character + 1,
  } : undefined;

  // The binary cuts long selections when it words the context.
  const selectionText = hasSelection ? editor.document.getText(editor.selection) : undefined;

  return {
    fileName: editor.document.fileName,
    path: editorPath(vscode, editor.document.uri, editor.document.fileName),
    languageId: editor.document.languageId,
    isActive,
    cursorLine: editor.selection.active.line + 1,
    cursorCharacter: editor.selection.active.character + 1,
    selection,
    selectionText,
  };
}

function editorPath(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri, fallback: string): string {
  if (typeof vscode.workspace.asRelativePath === "function") {
    return vscode.workspace.asRelativePath(uri, false);
  }
  return fallback;
}
