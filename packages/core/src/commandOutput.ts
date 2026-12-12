// Command output for the model: the head shows what started, the tail holds the
// error summary that test runners and compilers print last. The middle is cut
// so a long build log cannot fill a small local context window.
export const OUTPUT_HEAD_CHARS = 6000;
export const OUTPUT_TAIL_CHARS = 6000;

export class OutputBuffer {
  private head = "";
  private tail = "";
  private dropped = 0;
  private lines = 0;

  constructor(private readonly headChars = OUTPUT_HEAD_CHARS, private readonly tailChars = OUTPUT_TAIL_CHARS) {}

  append(text: string): void {
    this.lines += countNewlines(text);
    const room = this.headChars - this.head.length;
    if (room > 0) {
      this.head += text.slice(0, room);
      text = text.slice(room);
    }
    if (!text) return;
    this.tail += text;
    if (this.tail.length > this.tailChars) {
      this.dropped += this.tail.length - this.tailChars;
      this.tail = this.tail.slice(-this.tailChars);
    }
  }

  // Line count of the whole output, a trailing unterminated line included.
  get totalLines(): number {
    return this.lines + (this.endsOpen() ? 1 : 0);
  }

  render(): string {
    if (!this.dropped) return this.head + this.tail;
    return `${this.head}\n[... ${this.dropped} characters cut. Rerun a narrower command (one test, -x, -q) or filter the output to see them ...]\n${this.tail}`;
  }

  private endsOpen(): boolean {
    const last = this.tail || this.head;
    return last.length > 0 && !last.endsWith("\n");
  }
}

function countNewlines(text: string): number {
  let count = 0;
  for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) count++;
  return count;
}

export function commandResultText(exit: string, label: string, seconds: number, output: OutputBuffer): string {
  const lines = output.totalLines;
  return `${exit} (${label}), ${seconds.toFixed(1)} s, ${lines} line${lines === 1 ? "" : "s"} of output\n${output.render()}`.trim();
}
