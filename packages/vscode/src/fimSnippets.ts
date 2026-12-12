// The window of another file that shares the most identifiers with the code
// around the cursor (Jaccard similarity), as Copilot's neighbor snippets do.

export interface Snippet {
  filename: string;
  text: string;
  score: number;
}

const WINDOW_LINES = 40;
const STEP_LINES = 10;
const MIN_SCORE = 0.05;

export function bestSnippet(filename: string, text: string, reference: string): Snippet | undefined {
  const wanted = identifiers(reference);
  if (!wanted.size) return undefined;
  const lines = text.split("\n");
  let best: Snippet | undefined;
  for (let start = 0; start < Math.max(1, lines.length - WINDOW_LINES + STEP_LINES); start += STEP_LINES) {
    const window = lines.slice(start, start + WINDOW_LINES).join("\n");
    const score = jaccard(wanted, identifiers(window));
    if (score >= MIN_SCORE && (!best || score > best.score)) best = { filename, text: window, score };
  }
  return best;
}

function identifiers(text: string): Set<string> {
  return new Set(text.match(/[A-Za-z_][A-Za-z0-9_]{2,}/g) ?? []);
}

function jaccard(a: Set<string>, b: Set<string>): number {
  let shared = 0;
  for (const item of a) if (b.has(item)) shared++;
  const union = a.size + b.size - shared;
  return union ? shared / union : 0;
}
