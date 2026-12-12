// Recent suggestions, so typing along a shown suggestion, or deleting back to
// where one was shown, answers at once without a request.

interface Entry {
  // The prompt without the cursor line, which must not have changed.
  context: string;
  linePrefix: string;
  completion: string;
}

const MAX_ENTRIES = 32;

export class CompletionCache {
  private entries: Entry[] = [];

  remember(context: string, linePrefix: string, completion: string): void {
    if (!completion) return;
    this.entries = [{ context, linePrefix, completion }, ...this.entries.filter((entry) => !(entry.context === context && entry.linePrefix === linePrefix))]
      .slice(0, MAX_ENTRIES);
  }

  // The rest of a cached suggestion the user has started to type, or the whole
  // suggestion for the same spot.
  lookup(context: string, linePrefix: string): string | undefined {
    for (const entry of this.entries) {
      if (entry.context !== context || !linePrefix.startsWith(entry.linePrefix)) continue;
      const typed = linePrefix.slice(entry.linePrefix.length);
      if (entry.completion.startsWith(typed) && typed.length < entry.completion.length) {
        return entry.completion.slice(typed.length);
      }
    }
    return undefined;
  }

  clear(): void {
    this.entries = [];
  }
}

// The window text outside the cursor line: the lines before it and the lines
// after it. Typing on the cursor line leaves it unchanged.
export function cacheContext(prefix: string, suffix: string): string {
  const before = prefix.slice(0, prefix.lastIndexOf("\n") + 1);
  const newline = suffix.indexOf("\n");
  const after = newline < 0 ? "" : suffix.slice(newline);
  return `${before}\u0000${after}`;
}
