// read_file output: numbered lines plus where the window sits in the file.
// Without the total, a model that asked for "the file" saw lines 1-120 of a
// 3000-line file, asked again, got the same lines, and gave up.
export function readLineRange(
  source: { lineCount: number; lineAt(line: number): { text: string } },
  startLine: number,
  endLine: number,
  maxChars: number,
): string {
  const lines: string[] = [];
  let chars = 0;
  let last = startLine - 1;
  for (let line = startLine; line <= endLine; line++) {
    const text = source.lineAt(line - 1).text;
    chars += text.length + 1;
    if (chars > maxChars) break;
    lines.push(`${line}: ${text}`);
    last = line;
  }
  if (last < source.lineCount) {
    lines.push(`[lines ${startLine}-${last} of ${source.lineCount}; read on with start_line=${last + 1}, or search_files for a name]`);
  }
  return lines.join("\n");
}
