// What to ask the FIM model for and what to show of its answer. Pure functions,
// so the rules are tested without VS Code. The rules follow the common practice
// of Copilot, Continue, Tabby and twinny: single lines in the middle of code,
// whole blocks after a block opener or on an empty line, and nothing in the
// middle of a line that already continues.

export type MultiLineSetting = "auto" | "always" | "off";
export type CompletionMode = "skip" | "single" | "multi";

// Prefix lines start at a multiple of this, so the prompt head stays
// byte-identical while the cursor moves and llama.cpp reuses its cached prompt.
const PREFIX_ANCHOR_LINES = 32;
const PREFIX_MIN_LINES = 64;
const PREFIX_MAX_CHARS = 6000;
const SUFFIX_LINES = 48;
const SUFFIX_MAX_CHARS = 2000;
const MAX_BLOCK_LINES = 16;

export function multiLineSetting(value: unknown): MultiLineSetting {
  if (value === true) return "always";
  if (value === false) return "off";
  return value === "always" || value === "off" ? value : "auto";
}

export interface FimWindow {
  prefix: string;
  suffix: string;
}

// The window ends and starts at the cursor. lineAt reads one document line, so
// a large file is never copied whole per keystroke.
export function fimWindow(lineAt: (index: number) => string, lineCount: number, line: number, character: number): FimWindow {
  const lines = { slice: (from: number, to: number) => range(from, Math.min(to, lineCount)).map(lineAt) };
  let start = Math.max(0, Math.floor((line - PREFIX_MIN_LINES) / PREFIX_ANCHOR_LINES) * PREFIX_ANCHOR_LINES);
  const current = line < lineCount ? lineAt(line) : "";
  const prefixOf = (from: number) => [...lines.slice(from, line), current.slice(0, character)].join("\n");
  let prefix = prefixOf(start);
  // Whole anchor blocks are dropped, never single characters, for the same reason.
  while (prefix.length > PREFIX_MAX_CHARS && start + PREFIX_ANCHOR_LINES < line) {
    start += PREFIX_ANCHOR_LINES;
    prefix = prefixOf(start);
  }
  if (prefix.length > PREFIX_MAX_CHARS) prefix = prefix.slice(-PREFIX_MAX_CHARS);
  const after = [current.slice(character), ...lines.slice(line + 1, line + 1 + SUFFIX_LINES)];
  let suffix = after.join("\n");
  while (suffix.length > SUFFIX_MAX_CHARS && after.length > 1) {
    after.pop();
    suffix = after.join("\n");
  }
  return { prefix, suffix };
}

function range(from: number, to: number): number[] {
  return Array.from({ length: Math.max(0, to - from) }, (_, k) => from + k);
}

const CLOSERS_ONLY = /^[\s)\]}>"'`;,.]*$/;
const BLOCK_OPENER = /(?:[{([:]|=>|\bdo|\bthen|\belse)\s*$/;
const COMMENT_LINE = /^\s*(?:\/\/|#|\*|\/\*|--|%|!)/;

export function completionMode(linePrefix: string, lineSuffix: string, setting: MultiLineSetting): CompletionMode {
  // Text after the cursor that is more than closing brackets is code the user
  // is editing; a suggestion there mostly duplicates it.
  if (!CLOSERS_ONLY.test(lineSuffix)) return "skip";
  if (setting === "always") return "multi";
  if (setting === "off") return "single";
  if (COMMENT_LINE.test(linePrefix)) return "single";
  return !linePrefix.trim() || BLOCK_OPENER.test(linePrefix) ? "multi" : "single";
}

// The server may stop at the first line break, except where the answer starts
// on the next line.
export function stopsAtNewline(mode: Exclude<CompletionMode, "skip">, linePrefix: string): boolean {
  return mode === "single" && !BLOCK_OPENER.test(linePrefix);
}

export interface ShapeContext {
  linePrefix: string;
  // The last non-empty line before the cursor line: on an empty line after a
  // block opener the suggestion is that block's body.
  previousLine?: string;
  // The document after the cursor, from the rest of the cursor line on.
  suffix: string;
  mode: Exclude<CompletionMode, "skip">;
}

// Cuts a raw completion to what is worth showing: one line, or one block that
// ends where its indentation, a closing line or a return ends it, without
// lines the document already has. ended: the model stopped by itself. Many
// chat models with FIM tokens (Qwen4) never do and ramble on after the real
// answer, so a block that did not end by its structure shrinks to one line.
export function shapeCompletion(raw: string, context: ShapeContext, ended = true): string {
  const text = withoutRepeatedIndent(raw.replace(/\r\n/g, "\n"), context.linePrefix);
  let shaped = singleLine(text, context.linePrefix);
  if (context.mode === "multi") {
    const result = block(text, context, true);
    if (ended || result.done) shaped = result.text;
  }
  return dropEchoes(trimTrailingBlankLines(shaped), context.suffix);
}

// True once more tokens cannot change what shapeCompletion shows, so a
// streamed request can stop early.
// patience: statements to wait for a structural end. A model that never
// ends its answers gets little, so the request stops early.
export function shapeIsFinal(raw: string, context: ShapeContext, patience = MAX_BLOCK_LINES): boolean {
  const text = withoutRepeatedIndent(raw.replace(/\r\n/g, "\n"), context.linePrefix);
  if (context.mode === "single") return /\S[^\n]*\n/.test(text);
  const result = block(text, context, false);
  return result.done || result.lines > patience;
}

// On an indented empty line the model writes the indentation again.
function withoutRepeatedIndent(text: string, linePrefix: string): string {
  if (linePrefix.trim() || !linePrefix) return text;
  const leading = /^[ \t]*/.exec(text)![0];
  return text.slice(Math.min(leading.length, linePrefix.length));
}

function singleLine(text: string, linePrefix: string): string {
  // After a block opener the answer starts on the next line: show that one.
  if (text.startsWith("\n") && BLOCK_OPENER.test(linePrefix)) {
    const next = text.slice(1).split("\n").find((line) => line.trim());
    return next ? `\n${next}` : "";
  }
  return text.split("\n", 1)[0];
}

const ENDS_BLOCK = /^\s*(?:return|raise|throw|break|continue|exit|stop)\b/;
const CLOSING_LINE = /^\s*(?:[)\]}]|end\b)/;
// Lines at the statement's own indentation that continue it.
const CONTINUES = /^\s*(?:else\b|elif\b|except\b|finally\b|catch\b|case\b|default\b|}\s*(?:else|catch|finally)\b)/;

// final: the text is the whole answer, so its last line is complete too.
function block(text: string, context: ShapeContext, final: boolean): { text: string; done: boolean; lines: number } {
  const { linePrefix } = context;
  const lines = text.split("\n");
  const complete = final ? lines.length : lines.length - 1;
  const kept = [lines[0]];
  // Statements at the body's own indentation: rambling adds these, nested
  // blocks do not.
  let statements = 1;
  const finish = (done: boolean) => ({ text: kept.join("\n"), done, lines: statements });
  const blankLine = !linePrefix.trim();
  // An empty line right after "def f():" or "for (...) {" is that block's body.
  const bodyOfPrevious = blankLine && BLOCK_OPENER.test(context.previousLine ?? "");
  const firstLineIndent = blankLine && lines[0].trim() ? linePrefix.length + indentOf(lines[0]) : undefined;
  const currentIndent = bodyOfPrevious ? indentOf(context.previousLine!) : blankLine ? firstLineIndent ?? linePrefix.length : indentOf(linePrefix);
  // The opener may come with the completion: "function f(x)" + " {".
  const opens = bodyOfPrevious || BLOCK_OPENER.test(linePrefix) || BLOCK_OPENER.test(linePrefix + lines[0]);
  const firstBody = bodyOfPrevious ? firstLineIndent : lines.slice(1, Math.max(1, complete)).map((line) => line.trim() ? indentOf(line) : undefined).find((indent) => indent !== undefined);
  const bodyIndent = opens ? Math.max(firstBody ?? 0, currentIndent + 1) : currentIndent;
  if (!lines[0].trim() && !opens && complete > 0) return { text: "", done: true, lines: 0 };
  let blanks = 0;
  let returned = ENDS_BLOCK.test(linePrefix + lines[0]) && (bodyOfPrevious || !opens);
  for (let i = 1; i < complete; i++) {
    const line = lines[i];
    if (kept.length >= MAX_BLOCK_LINES) return finish(true);
    if (!line.trim()) {
      if (++blanks >= 2) return finish(true);
      kept.push(line);
      continue;
    }
    blanks = 0;
    if (repeatsTwice(kept, line)) return finish(true);
    const indent = indentOf(line);
    if (!bodyOfPrevious && indent === currentIndent && CONTINUES.test(line) && !returned) {
      kept.push(line);
      continue;
    }
    if (indent < bodyIndent || returned) {
      // The line that closes the opened block belongs to it.
      if (opens && indent >= currentIndent && indent < bodyIndent && CLOSING_LINE.test(line)) kept.push(line);
      return finish(true);
    }
    kept.push(line);
    if (indent === bodyIndent) statements++;
    if (indent === bodyIndent && ENDS_BLOCK.test(line)) returned = true;
  }
  return finish(false);
}

function repeatsTwice(kept: string[], line: string): boolean {
  return kept.length >= 2 && kept.at(-1) === line && kept.at(-2) === line;
}

function trimTrailingBlankLines(text: string): string {
  return text.replace(/(?:\n[ \t]*)+$/, "");
}

// A completion that ends with the lines the document continues with would
// insert them twice.
function dropEchoes(text: string, suffix: string): string {
  if (!text.trim()) return "";
  const next = suffix.split("\n").map((line) => line.trim()).filter(Boolean);
  const lines = text.split("\n");
  while (lines.length > 1 && next.length) {
    const last = lines.at(-1)!.trim();
    if (!last || last !== next[0]) break;
    lines.pop();
  }
  const result = trimTrailingBlankLines(lines.join("\n"));
  const restOfLine = suffix.split("\n", 1)[0].trim();
  if (restOfLine && result.trim() === restOfLine) return "";
  if (next.length && !result.includes("\n") && result.trim() === next[0] && !restOfLine && result.trim().length > 2) return "";
  return result;
}

function indentOf(line: string): number {
  const match = /^[ \t]*/.exec(line)![0];
  return match.replace(/\t/g, "    ").length;
}
