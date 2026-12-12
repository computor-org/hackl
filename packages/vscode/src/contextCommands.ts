import * as vscode from "vscode";
import type { ChatViewProvider } from "./chatView";
import {
  BasketService,
  HacklTarget,
  createMarkdownSectionTarget,
  createCurrentFileTarget,
  createSourceRangeTarget,
  describeTarget,
} from "./basket";
import type { AnnotationController } from "./annotations";
import { targetRevealLocation } from "@hackl/core";
import { buildLastCommitTarget, buildStagedChangesTarget } from "./gitTargets";
import { handleAnnotationReply, handleDeleteAnnotationThread, handleResolveAnnotationThread } from "./annotationCommands";
import type { createDebugLog } from "./debugLog";

// Commands that put editor context into the chat basket and act on review
// annotations.
export function registerContextCommands(
  basket: BasketService,
  annotations: AnnotationController,
  view: ChatViewProvider,
  debug: ReturnType<typeof createDebugLog> | undefined,
): vscode.Disposable[] {
  return [
    vscode.commands.registerCommand("hackl.attachContext", async () => {
      const picked = await vscode.window.showQuickPick(
        [
          { label: "Selection", command: "hackl.addSelectionToContext" },
          { label: "Current file", command: "hackl.addCurrentFileToContext" },
          { label: "Staged changes", command: "hackl.addStagedChangesToContext" },
          { label: "Last commit", command: "hackl.addLastCommitToContext" },
          { label: "Markdown section", command: "hackl.addMarkdownSectionToContext" },
        ],
        { title: "Attach context", placeHolder: "Choose what Hackl should include" },
      );
      if (picked) await vscode.commands.executeCommand(picked.command);
    }),
    vscode.commands.registerCommand("hackl.replyToAnnotationThread", async (reply: vscode.CommentReply) => {
            await handleAnnotationReply(reply, basket, annotations);
      await vscode.commands.executeCommand("hackl.chat");
      view.notifyStatus(
        `Reply attached to context from ${vscode.workspace.asRelativePath(reply.thread.uri, false)}:${(reply.thread.range?.start.line ?? 0) + 1}`,
      );
    }),
    vscode.commands.registerCommand("hackl.addAnnotationNote", async () => {
      await vscode.commands.executeCommand("workbench.action.addComment");
    }),
    vscode.commands.registerCommand("hackl.deleteAnnotationThread", (thread: vscode.CommentThread) => {
            handleDeleteAnnotationThread(thread, basket, annotations);
    }),
    vscode.commands.registerCommand("hackl.resolveAnnotationThread", (thread: vscode.CommentThread) => {
            const n = handleResolveAnnotationThread(thread, basket, annotations);
      vscode.window.setStatusBarMessage(
        n > 0 ? `Hackl: resolved annotation thread` : "Hackl: annotation thread already resolved",
        2000,
      );
    }),
    vscode.commands.registerCommand("hackl.addSelectionToContext", async () => {
      const editor = vscode.window.activeTextEditor;
      if (!editor || editor.selection.isEmpty) {
        vscode.window.showInformationMessage("Hackl: select code in the editor first.");
        return;
      }
      const target = createSourceRangeTarget(editor);
      if (target) addAndReveal(basket, target, view);
    }),
    vscode.commands.registerCommand("hackl.addCurrentFileToContext", () => {
      const editor = vscode.window.activeTextEditor;
      if (!editor) {
        vscode.window.showInformationMessage("Hackl: open a file first.");
        return;
      }
      const target = createCurrentFileTarget(editor);
      if (target) addAndReveal(basket, target, view);
    }),
    vscode.commands.registerCommand("hackl.addMarkdownSectionToContext", async () => {
      const editor = vscode.window.activeTextEditor;
      if (!editor) {
        vscode.window.showInformationMessage("Hackl: open a Markdown file first.");
        return;
      }
      const target = createMarkdownSectionTarget(editor);
      if (!target) {
        vscode.window.showInformationMessage("Hackl: active document is not Markdown.");
        return;
      }
      addAndReveal(basket, target, view);
    }),
    vscode.commands.registerCommand("hackl.clearContext", () => {
      basket.clear();
    }),
    vscode.commands.registerCommand("hackl.addStagedChangesToContext", async () => {
      const result = await buildStagedChangesTarget();
      if ("error" in result) {
        vscode.window.showWarningMessage(`Hackl: ${result.error}`);
        return;
      }
      addAndReveal(basket, result, view);
    }),
    vscode.commands.registerCommand("hackl.addLastCommitToContext", async () => {
      const result = await buildLastCommitTarget();
      if ("error" in result) {
        vscode.window.showWarningMessage(`Hackl: ${result.error}`);
        return;
      }
      addAndReveal(basket, result, view);
    }),
    vscode.commands.registerCommand("hackl.clearAnnotations", () => {
      annotations?.clear();
    }),
    vscode.commands.registerCommand("hackl.discardLastAnnotations", () => {
      const n = annotations?.discardLastBatch() ?? 0;
      vscode.window.setStatusBarMessage(
        n > 0 ? `Hackl: discarded ${n} annotation${n === 1 ? "" : "s"}` : "Hackl: no recent annotations to discard",
        2000,
      );
    }),
    vscode.commands.registerCommand("hackl.dismissFocusedEmptyComment", async () => {
      // Escape on an empty draft reply: ask VS Code to hide/dispose the
      // widget. `workbench.action.hideComment` is the bound Escape command on
      // newer VS Code; we also defensively call `editor.action.cancelComment`
      // and let the comment service tear down the draft thread.
      const tried: string[] = [];
      for (const id of ["workbench.action.hideComment", "editor.action.cancelComment"]) {
        try {
          await vscode.commands.executeCommand(id);
          tried.push(id);
          break;
        } catch (error) {
          debug?.("annotations.dismissOnEscape.failed", { id, error: String(error) });
        }
      }
      if (tried.length === 0) {
        debug?.("annotations.dismissOnEscape.noCommandWorked");
      }
    }),
    vscode.commands.registerCommand("hackl.revealTarget", async (id: string) => {
      const target = basket.list().find((t) => t.id === id);
      if (!target) return;
      const location = targetRevealLocation(target);
      if (!location) return;
      try {
        const doc = await vscode.workspace.openTextDocument(vscode.Uri.parse(location.uri));
        const editor = await vscode.window.showTextDocument(doc, { preview: false });
        if (location.startLine !== undefined) {
          const start = new vscode.Position(Math.max(0, location.startLine - 1), 0);
          const end = new vscode.Position(Math.max(0, (location.endLine ?? location.startLine) - 1), 0);
          editor.selection = new vscode.Selection(start, end);
          editor.revealRange(new vscode.Range(start, end), vscode.TextEditorRevealType.InCenter);
        }
      } catch (error) {
        vscode.window.showWarningMessage(
          `Hackl: could not reveal ${describeTarget(target)} (${error instanceof Error ? error.message : String(error)}).`,
        );
      }
    }),
  ];
}

function addAndReveal(basket: BasketService, target: HacklTarget, view: ChatViewProvider): void {
  basket.add(target);
  view.show();
  vscode.window.setStatusBarMessage(`Hackl: added ${describeTarget(target)}`, 2000);
}

