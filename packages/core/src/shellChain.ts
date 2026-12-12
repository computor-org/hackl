// Shell lines made of plain commands, such as `cd build && make -j4` or
// `grep -n foo src/*.f90 | head -20`. Models write these by habit; refusing
// them costs a tool call per step and often a failed one. A line is accepted
// only when it splits into word-only commands joined by && || ; | and
// redirections to files. Each command is then judged on its own, as Codex
// does with `bash -lc` scripts. Command substitution, backticks, process
// substitution, here-documents and background jobs make the line opaque and
// stay refused.

export interface ShellChain {
  commands: string[][];
  // Files the line writes or reads through redirection, for the path check.
  redirects: string[];
}

const OPAQUE = ["$(", "`", "<(", ">(", "<<"];

// A cmd string with shell syntax, or an operator standing alone in args. A
// "$" or "|" inside an argument such as a grep pattern is literal text: those
// commands run without a shell, as before.
export function looksLikeShellLine(words: string[]): boolean {
  const [cmd = "", ...args] = words;
  return /[;|<>&`$]/.test(cmd) || args.some((arg) => /^(?:&&|\|\||;|\||\d?>>?|<|\d?>&\d|&)$/.test(arg));
}

// undefined when the line is not a plain chain.
export function parseShellChain(line: string): ShellChain | undefined {
  if (OPAQUE.some((token) => line.includes(token)) || /[\r\n]/.test(line)) return undefined;
  const tokens = tokenize(line);
  if (!tokens) return undefined;
  const commands: string[][] = [];
  const redirects: string[] = [];
  let current: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    const token = tokens[i];
    if (token.operator && ["&&", "||", ";", "|"].includes(token.text)) {
      if (!current.length) return undefined;
      commands.push(current);
      current = [];
      continue;
    }
    if (token.operator) {
      // 2>&1 and the like join streams; any other redirection names a file.
      if (/^\d?>&\d$/.test(token.text)) continue;
      const target = tokens[i + 1];
      if (!target || target.operator) return undefined;
      redirects.push(target.text);
      i++;
      continue;
    }
    current.push(token.text);
  }
  if (!current.length) return undefined;
  commands.push(current);
  return { commands, redirects };
}

interface Token {
  text: string;
  operator: boolean;
}

function tokenize(line: string): Token[] | undefined {
  const tokens: Token[] = [];
  let word = "";
  let inWord = false;
  const flush = () => {
    if (inWord) tokens.push({ text: word, operator: false });
    word = "";
    inWord = false;
  };
  for (let i = 0; i < line.length; i++) {
    const char = line[i];
    if (char === "'") {
      const end = line.indexOf("'", i + 1);
      if (end < 0) return undefined;
      word += line.slice(i + 1, end);
      inWord = true;
      i = end;
    } else if (char === "\"") {
      let j = i + 1;
      for (; j < line.length && line[j] !== "\""; j++) {
        if (line[j] === "\\" && j + 1 < line.length) j++;
        if (line[j] === "$") return undefined;
      }
      if (j >= line.length) return undefined;
      word += line.slice(i + 1, j).replace(/\\(["\\])/g, "$1");
      inWord = true;
      i = j;
    } else if (char === "\\" && i + 1 < line.length) {
      word += line[++i];
      inWord = true;
    } else if (/\s/.test(char)) {
      flush();
    } else if (char === "$") {
      // Variables expand to unknown text, which the policy cannot judge.
      return undefined;
    } else {
      const operator = /^(\d?>>|\d?>&\d|\d?>|<|&&|\|\||;|\||&)/.exec(line.slice(i))?.[0];
      if (operator && !(operator === "&")) {
        flush();
        tokens.push({ text: operator, operator: true });
        i += operator.length - 1;
      } else if (operator === "&") {
        return undefined;
      } else {
        word += char;
        inWord = true;
      }
    }
  }
  flush();
  return tokens;
}
