import type * as vscodeTypes from "vscode";

// Errors the language server reports after an agent edit, appended to the
// tool result. Small models often leave a type or syntax error behind; seeing
// it at once saves a test run or a broken next turn.

const WAIT_MS = 1000;
const MAX_REPORTED = 10;

export function errorKeys(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri): Set<string> {
  return new Set(errors(vscode, uri).map((d) => d.message));
}

export async function newErrorsReport(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri, before: Set<string>): Promise<string> {
  await diagnosticsChange(vscode, uri);
  const fresh = errors(vscode, uri).filter((d) => !before.has(d.message)).slice(0, MAX_REPORTED);
  if (!fresh.length) return "";
  return `\nNew errors after this edit:\n${fresh.map((d) => `${d.range.start.line + 1}: ${d.message.split("\n")[0]}`).join("\n")}`;
}

function errors(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri): vscodeTypes.Diagnostic[] {
  return vscode.languages.getDiagnostics(uri).filter((d) => d.severity === vscode.DiagnosticSeverity.Error);
}

// The first diagnostics update for the file, or nothing within WAIT_MS when no
// language server watches it.
function diagnosticsChange(vscode: typeof vscodeTypes, uri: vscodeTypes.Uri): Promise<void> {
  return new Promise((resolve) => {
    const done = () => { clearTimeout(timer); subscription.dispose(); resolve(); };
    const timer = setTimeout(done, WAIT_MS);
    const subscription = vscode.languages.onDidChangeDiagnostics((event) => {
      if (event.uris.some((changed) => changed.toString() === uri.toString())) done();
    });
  });
}
