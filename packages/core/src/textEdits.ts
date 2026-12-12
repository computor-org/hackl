// Locating replace_text hunks. Exact text wins. Local models often get the
// indentation, trailing spaces or typographic quotes of a hunk slightly wrong,
// so whole-line matching then ignores exactly those differences, one tier at a
// time, and still requires a unique match. Looser similarity matching is left
// out on purpose: it applies edits in the wrong place without saying so.

export interface TextEdit {
  old_text: string;
  new_text: string;
}

export type MatchKind = "exact" | "trailing-space" | "indent" | "punctuation" | "line-numbers";

interface Located {
  start: number;
  end: number;
  replacement: string;
  kind: MatchKind;
}

type LocateResult = { ok: true; located: Located } | { ok: false; reason: "none" | "several" };

export type EditResult =
  | { ok: true; text: string; kinds: MatchKind[] }
  | { ok: false; error: string };

// Hunks apply in order, each to the text the earlier ones left, and all or
// nothing: the first failure leaves the file untouched.
export function applyTextEdits(text: string, edits: TextEdit[]): EditResult {
  let current = text;
  const kinds: MatchKind[] = [];
  for (let i = 0; i < edits.length; i++) {
    const result = locateEdit(current, edits[i]);
    if (!result.ok) return { ok: false, error: missMessage(current, edits, i, result.reason) };
    const { start, end, replacement, kind } = result.located;
    current = current.slice(0, start) + replacement + current.slice(end);
    kinds.push(kind);
  }
  return { ok: true, text: current, kinds };
}

const KIND_NOTE: Record<Exclude<MatchKind, "exact">, string> = {
  "trailing-space": "ignoring trailing spaces",
  indent: "ignoring indentation; new_text was re-indented to match",
  punctuation: "ignoring quote and dash styles",
  "line-numbers": "after removing read_file line numbers",
};

// The tool result, so the model learns which of its hunks needed help.
export function editSummary(path: string, kinds: MatchKind[]): string {
  const head = kinds.length > 1 ? `Applied ${kinds.length} edits in ${path}.` : `Replaced text in ${path}.`;
  const notes = kinds.flatMap((kind, i) => kind === "exact" ? [] : [`${kinds.length > 1 ? `Edit ${i + 1} ` : ""}matched ${KIND_NOTE[kind]}.`]);
  return [head, ...notes].join(" ");
}

export function locateEdit(text: string, edit: TextEdit): LocateResult {
  const exact = locateExact(text, edit);
  if (exact.ok || exact.reason === "several") return exact;
  for (const tier of LINE_TIERS) {
    const found = locateLines(text, edit, tier);
    if (found.ok || found.reason === "several") return found;
  }
  const stripped = stripLineNumbers(edit.old_text);
  if (stripped !== undefined) {
    const found = locateEdit(text, { old_text: stripped, new_text: stripLineNumbers(edit.new_text) ?? edit.new_text });
    return found.ok ? { ok: true, located: { ...found.located, kind: "line-numbers" } } : found;
  }
  return { ok: false, reason: "none" };
}

function locateExact(text: string, edit: TextEdit): LocateResult {
  const first = text.indexOf(edit.old_text);
  if (first < 0) return { ok: false, reason: "none" };
  if (text.indexOf(edit.old_text, first + 1) >= 0) return { ok: false, reason: "several" };
  return { ok: true, located: { start: first, end: first + edit.old_text.length, replacement: edit.new_text, kind: "exact" } };
}

interface Line {
  text: string;
  start: number;
  // End of the text, before the line break.
  end: number;
}

function splitLines(text: string): Line[] {
  const lines: Line[] = [];
  let start = 0;
  for (const match of text.matchAll(/\r?\n/g)) {
    lines.push({ text: text.slice(start, match.index), start, end: match.index });
    start = match.index + match[0].length;
  }
  lines.push({ text: text.slice(start), start, end: text.length });
  return lines;
}

// Hunk lines without the final line break, which whole-line matching keeps.
function hunkLines(text: string): string[] {
  return text.replace(/\r?\n$/, "").split(/\r?\n/);
}

interface LineTier {
  kind: MatchKind;
  same(fileLine: string, hunkLine: string): boolean;
}

const LINE_TIERS: LineTier[] = [
  { kind: "trailing-space", same: (a, b) => a.trimEnd() === b.trimEnd() },
  { kind: "indent", same: (a, b) => a.trim() === b.trim() },
  { kind: "punctuation", same: (a, b) => asciiPunctuation(a.trim()) === asciiPunctuation(b.trim()) },
];

function locateLines(text: string, edit: TextEdit, tier: LineTier): LocateResult {
  const fileLines = splitLines(text);
  const oldLines = hunkLines(edit.old_text);
  if (oldLines.every((line) => !line.trim())) return { ok: false, reason: "none" };
  let found: number | undefined;
  for (let i = 0; i + oldLines.length <= fileLines.length; i++) {
    if (!oldLines.every((line, k) => tier.same(fileLines[i + k].text, line))) continue;
    if (tier.kind !== "trailing-space" && indentShift(fileLines.slice(i, i + oldLines.length).map((l) => l.text), oldLines) === undefined) continue;
    if (found !== undefined) return { ok: false, reason: "several" };
    found = i;
  }
  if (found === undefined) return { ok: false, reason: "none" };
  const matched = fileLines.slice(found, found + oldLines.length);
  const eol = text.slice(matched[0].end, matched[0].end + 2).startsWith("\r\n") ? "\r\n" : "\n";
  const shift = indentShift(matched.map((line) => line.text), oldLines) ?? { add: "", remove: "" };
  const newLines = edit.new_text === "" ? [] : hunkLines(edit.new_text).map((line) => reindent(line, shift));
  return {
    ok: true,
    located: { start: matched[0].start, end: matched.at(-1)!.end, replacement: newLines.join(eol), kind: tier.kind },
  };
}

// The file indents the hunk by a constant prefix more (add) or less (remove).
// Anything else, such as tabs against spaces on some lines, is not one shift.
function indentShift(fileLines: string[], oldLines: string[]): { add: string; remove: string } | undefined {
  let shift: { add: string; remove: string } | undefined;
  for (let k = 0; k < oldLines.length; k++) {
    if (!oldLines[k].trim()) continue;
    const fileIndent = leading(fileLines[k]);
    const oldIndent = leading(oldLines[k]);
    const next = fileIndent.endsWith(oldIndent) ? { add: fileIndent.slice(0, fileIndent.length - oldIndent.length), remove: "" }
      : oldIndent.endsWith(fileIndent) ? { add: "", remove: oldIndent.slice(0, oldIndent.length - fileIndent.length) }
      : undefined;
    if (!next || (shift && (shift.add !== next.add || shift.remove !== next.remove))) return undefined;
    shift = next;
  }
  return shift;
}

function reindent(line: string, shift: { add: string; remove: string }): string {
  if (!line.trim()) return line;
  if (shift.remove && line.startsWith(shift.remove)) return line.slice(shift.remove.length);
  return shift.add + line;
}

function leading(line: string): string {
  return /^[ \t]*/.exec(line)![0];
}

function asciiPunctuation(text: string): string {
  return text
    .replace(/[\u2018\u2019\u201a\u201b]/g, "'")
    .replace(/[\u201c\u201d\u201e\u201f]/g, "\"")
    .replace(/[\u2010-\u2015\u2212]/g, "-")
    .replace(/\u2026/g, "...")
    .replace(/[\u00a0\u2000-\u200b\u202f\u205f\u3000]/g, " ");
}

// Models copy the "12: " prefixes of read_file output into old_text.
function stripLineNumbers(text: string): string | undefined {
  const lines = text.split("\n");
  const numbered = lines.filter((line) => line.trim());
  if (!numbered.length || !numbered.every((line) => /^\s*\d+: /.test(line))) return undefined;
  return lines.map((line) => line.replace(/^\s*\d+: /, "")).join("\n");
}

const HINT_LINES = 12;

// What the model needs to fix the hunk in one retry instead of re-reading the file.
function missMessage(text: string, edits: TextEdit[], index: number, reason: "none" | "several"): string {
  const which = edits.length > 1 ? `Edit ${index + 1} of ${edits.length}: ` : "";
  const unchanged = edits.length > 1 ? " Nothing was changed. Resend all edits with this one corrected." : " Nothing was changed.";
  const edit = edits[index];
  if (reason === "several") {
    return `${which}old_text matches several places. Add surrounding lines so it matches once.${unchanged}`;
  }
  if (edit.new_text.trim() && text.includes(edit.new_text)) {
    return `${which}old_text was not found, but new_text is already in the file, so this edit may already be applied.${unchanged}`;
  }
  const nearest = nearestLines(text, edit.old_text);
  const hint = nearest ? `\nThe closest lines in the file are:\n${nearest}` : " Read the file again before retrying.";
  return `${which}old_text was not found.${unchanged}${hint}`;
}

// The window where most hunk lines appear, ignoring whitespace, if at least
// half of them do.
function nearestLines(text: string, oldText: string): string | undefined {
  const fileLines = splitLines(text).map((line) => line.text);
  const oldLines = hunkLines(oldText).map((line) => line.trim()).filter(Boolean);
  if (!oldLines.length) return undefined;
  const wanted = new Set(oldLines);
  let best = { start: -1, votes: 0 };
  for (let i = 0; i < fileLines.length; i++) {
    let votes = 0;
    for (let k = 0; k < oldLines.length && i + k < fileLines.length; k++) {
      if (wanted.has(fileLines[i + k].trim())) votes++;
    }
    if (votes > best.votes) best = { start: i, votes };
  }
  if (best.votes * 2 < oldLines.length) return undefined;
  const from = Math.max(0, best.start - 1);
  const to = Math.min(fileLines.length, from + Math.min(HINT_LINES, oldLines.length + 2));
  return fileLines.slice(from, to).map((line, k) => `${from + k + 1}: ${line}`).join("\n");
}

// Whole-file rewrites suit small files, where models make fewer mistakes than
// with hunks. Larger files and rewrites that elide code ("... rest unchanged")
// would silently lose text.
export const MAX_OVERWRITE_LINES = 400;
const ELISION = /^\s*(?:\/\/|#|\/\*|<!--|--)?\s*\.\.\.?\s*(?:\(?\s*)?(?:existing|rest|remaining|unchanged|same|other|previous)\b/im;

export function overwriteRefusal(path: string, existing: string, content: string): string | undefined {
  const lines = existing.split("\n").length;
  if (lines > MAX_OVERWRITE_LINES) {
    return `${path} has ${lines} lines; overwrite is for files up to ${MAX_OVERWRITE_LINES} lines. Use replace_text.`;
  }
  if (ELISION.test(content)) {
    return "content elides code (\"... existing code\"). Write the whole file, or use replace_text.";
  }
  return undefined;
}
