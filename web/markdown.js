// Markdown for the web UI and the VS Code chat, which loads a copy made at
// build time. html: false is the XSS contract for every innerHTML sink; math
// goes to KaTeX with trust off, and code is escaped before it is colored.
"use strict";
(function () {
  const md = window.markdownit({ html: false, linkify: true, breaks: false });
  const escapeHtml = md.utils.escapeHtml;

  function renderMath(source, displayMode) {
    return window.katex.renderToString(source, { displayMode, throwOnError: false, strict: false, trust: false });
  }

  // Pandoc's rule keeps prices as text: no space after the opening $, none
  // before the closing one, and no digit after it.
  function dollarInline(state, silent) {
    const src = state.src;
    const pos = state.pos;
    if (src.charCodeAt(pos) !== 0x24) return false;
    const display = src.charCodeAt(pos + 1) === 0x24;
    const open = display ? 2 : 1;
    const next = src[pos + open];
    if (next === undefined || next === " " || (!display && pos > 0 && /\w/.test(src[pos - 1]))) return false;
    let end = pos + open;
    for (;;) {
      end = src.indexOf(display ? "$$" : "$", end);
      if (end < 0) return false;
      if (src[end - 1] === "\\") { end += 1; continue; }
      if (!display && (src[end - 1] === " " || /\d/.test(src[end + 1] || ""))) return false;
      break;
    }
    if (end === pos + open) return false;
    if (!silent) {
      const token = state.push(display ? "math_display_inline" : "math_inline", "math", 0);
      token.content = src.slice(pos + open, end);
    }
    state.pos = end + open;
    return true;
  }

  function parenInline(state, silent) {
    const src = state.src;
    const pos = state.pos;
    if (src.charCodeAt(pos) !== 0x5c) return false;
    const kind = src[pos + 1];
    if (kind !== "(" && kind !== "[") return false;
    const close = kind === "(" ? "\\)" : "\\]";
    const end = src.indexOf(close, pos + 2);
    if (end < 0) return false;
    if (!silent) {
      const token = state.push(kind === "(" ? "math_inline" : "math_display_inline", "math", 0);
      token.content = src.slice(pos + 2, end);
    }
    state.pos = end + 2;
    return true;
  }

  // Display math on lines of its own: $$ … $$ or \[ … \].
  function mathBlock(state, startLine, endLine, silent) {
    const first = state.src.slice(state.bMarks[startLine] + state.tShift[startLine], state.eMarks[startLine]);
    const open = first.startsWith("$$") ? "$$" : first.startsWith("\\[") ? "\\[" : null;
    if (!open) return false;
    const close = open === "$$" ? "$$" : "\\]";
    const rest = first.slice(2);
    const lines = [];
    let next = startLine;
    let found = rest.trimEnd().endsWith(close) && rest.trim().length >= close.length;
    if (found) {
      lines.push(rest.trimEnd().slice(0, -close.length));
    } else {
      lines.push(rest);
      for (next = startLine + 1; next < endLine; next++) {
        const line = state.src.slice(state.bMarks[next] + state.tShift[next], state.eMarks[next]);
        const at = line.indexOf(close);
        if (at >= 0) {
          lines.push(line.slice(0, at));
          found = true;
          break;
        }
        lines.push(line);
      }
    }
    if (!found) return false;
    if (!silent) {
      const token = state.push("math_block", "math", 0);
      token.block = true;
      token.content = lines.join("\n").trim();
      token.map = [startLine, next + 1];
    }
    state.line = next + 1;
    return true;
  }

  md.inline.ruler.before("escape", "math_paren", parenInline);
  md.inline.ruler.before("escape", "math_dollar", dollarInline);
  md.block.ruler.before("fence", "math_block", mathBlock, { alt: ["paragraph", "reference", "blockquote"] });
  md.renderer.rules.math_inline = (tokens, idx) => renderMath(tokens[idx].content, false);
  md.renderer.rules.math_display_inline = (tokens, idx) => renderMath(tokens[idx].content, true);
  md.renderer.rules.math_block = (tokens, idx) => `<div class="math-block">${renderMath(tokens[idx].content, true)}</div>\n`;

  // Code: a language label, a copy button and colored tokens.
  md.renderer.rules.fence = (tokens, idx) => {
    const token = tokens[idx];
    const lang = (token.info || "").trim().split(/\s+/)[0];
    const label = lang ? `<span class="code-lang">${escapeHtml(lang)}</span>` : "<span></span>";
    return `<div class="code-block"><div class="code-head">${label}` +
      `<button class="code-copy" type="button" title="Copy code" aria-label="Copy code">Copy</button></div>` +
      `<pre><code>${highlight(token.content, lang)}</code></pre></div>\n`;
  };
  md.renderer.rules.table_open = () => '<div class="table-wrap"><table>\n';
  md.renderer.rules.table_close = () => "</table></div>\n";
  const linkOpen = md.renderer.rules.link_open || ((tokens, idx, options, env, self) => self.renderToken(tokens, idx, options));
  md.renderer.rules.link_open = (tokens, idx, options, env, self) => {
    tokens[idx].attrSet("target", "_blank");
    tokens[idx].attrSet("rel", "noopener noreferrer");
    return linkOpen(tokens, idx, options, env, self);
  };

  // Enough of each grammar for comments, strings, numbers and keywords; the
  // terminal uses the same word lists (internal/term/highlight.go).
  const C = "auto break case char const continue default do double else enum extern float for goto if inline int long register return short signed sizeof static struct switch typedef union unsigned void volatile while bool true false NULL nullptr";
  const JS = "break case catch class const continue debugger default delete do else export extends finally for function if import in instanceof let new return super switch this throw try typeof var void while with yield async await of static get set null undefined true false interface type enum implements readonly as from";
  const LANGS = {
    go: { kw: "break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota", line: ["//"], block: ["/*", "*/"], quotes: "\"'`" },
    python: { kw: "and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield None True False match case self", line: ["#"], quotes: "\"'" },
    c: { kw: C, line: ["//"], block: ["/*", "*/"], quotes: "\"'" },
    cpp: { kw: C + " class namespace template typename public private protected virtual override new delete this using try catch throw operator constexpr noexcept final friend mutable explicit std", line: ["//"], block: ["/*", "*/"], quotes: "\"'" },
    fortran: { kw: "program end module use implicit none integer real complex logical character type class contains subroutine function call return if then else elseif endif do enddo while select case default allocate deallocate allocatable intent in out inout parameter dimension pointer target public private interface procedure pure elemental recursive result stop print write read open close format associate block exit cycle where forall save data common include only abstract extends generic import kind len optional value bind present associated allocated size shape", line: ["!"], quotes: "\"'", fold: true },
    javascript: { kw: JS, line: ["//"], block: ["/*", "*/"], quotes: "\"'`" },
    rust: { kw: "as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait true type unsafe use where while", line: ["//"], block: ["/*", "*/"], quotes: "\"" },
    shell: { kw: "if then else elif fi for while until do done case esac function in return local export source exit set unset", line: ["#"], quotes: "\"'" },
    json: { kw: "true false null", quotes: "\"" },
    yaml: { kw: "true false null yes no on off", line: ["#"], quotes: "\"'" },
    java: { kw: "abstract boolean break byte case catch char class const continue default do double else enum extends final finally float for if implements import instanceof int interface long native new package private protected public return short static super switch synchronized this throw throws try void volatile while true false null var record", line: ["//"], block: ["/*", "*/"], quotes: "\"'" },
    julia: { kw: "function end if else elseif for while return module using import struct mutable begin let local global const true false nothing do try catch finally abstract type macro quote", line: ["#"], quotes: "\"" },
    cmake: { kw: "if else elseif endif foreach endforeach function endfunction macro endmacro set add_executable add_library target_link_libraries project cmake_minimum_required find_package include option message install", line: ["#"], quotes: "\"", fold: true },
  };
  const ALIASES = {
    golang: "go", py: "python", python3: "python", h: "c", "c++": "cpp", cc: "cpp", hpp: "cpp", cxx: "cpp",
    f: "fortran", f90: "fortran", f95: "fortran", f03: "fortran", f08: "fortran", for: "fortran",
    js: "javascript", jsx: "javascript", ts: "javascript", tsx: "javascript", typescript: "javascript", mjs: "javascript",
    rs: "rust", sh: "shell", bash: "shell", zsh: "shell", console: "shell", yml: "yaml", toml: "yaml", ini: "yaml",
    jl: "julia", kotlin: "java",
  };
  for (const lang of Object.values(LANGS)) lang.words = new Set(lang.kw.split(" "));

  const span = (cls, text) => `<span class="hl-${cls}">${escapeHtml(text)}</span>`;

  function highlight(code, tag) {
    const name = ALIASES[(tag || "").toLowerCase()] || (tag || "").toLowerCase();
    if (name === "diff" || name === "patch") {
      return code.split("\n").map((line) =>
        line.startsWith("+") ? span("add", line) : line.startsWith("-") ? span("del", line) :
          line.startsWith("@@") ? span("num", line) : escapeHtml(line)).join("\n");
    }
    const lang = LANGS[name];
    if (!lang) return escapeHtml(code);
    let out = "";
    let inBlock = false;
    for (const [n, line] of code.split("\n").entries()) {
      if (n > 0) out += "\n";
      let i = 0;
      while (i < line.length) {
        if (inBlock) {
          const end = line.indexOf(lang.block[1], i);
          const stop = end < 0 ? line.length : end + lang.block[1].length;
          out += span("com", line.slice(i, stop));
          inBlock = end < 0;
          i = stop;
          continue;
        }
        const rest = line.slice(i);
        if ((lang.line || []).some((c) => rest.startsWith(c))) { out += span("com", rest); break; }
        if (lang.block && rest.startsWith(lang.block[0])) { out += span("com", lang.block[0]); i += lang.block[0].length; inBlock = true; continue; }
        const c = line[i];
        if (lang.quotes.includes(c)) {
          let j = i + 1;
          while (j < line.length && line[j] !== c) j += line[j] === "\\" ? 2 : 1;
          j = Math.min(j + 1, line.length);
          out += span("str", line.slice(i, j));
          i = j;
        } else if (/[0-9]/.test(c) && (i === 0 || !/\w/.test(line[i - 1]))) {
          const m = /^[\w.]+/.exec(rest)[0];
          out += span("num", m);
          i += m.length;
        } else if (/\w/.test(c)) {
          const m = /^\w+/.exec(rest)[0];
          out += lang.words.has(lang.fold ? m.toLowerCase() : m) ? span("kw", m) : escapeHtml(m);
          i += m.length;
        } else {
          out += escapeHtml(c);
          i += 1;
        }
      }
    }
    return out;
  }

  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      const area = document.createElement("textarea");
      area.value = text;
      document.body.appendChild(area);
      area.select();
      const ok = document.execCommand("copy");
      area.remove();
      return ok;
    }
  }

  document.addEventListener("click", async (event) => {
    const button = event.target instanceof Element ? event.target.closest(".code-copy") : null;
    if (!button) return;
    const code = button.closest(".code-block")?.querySelector("code");
    if (!code) return;
    const ok = await copyText(code.textContent);
    button.textContent = ok ? "Copied" : "Copy failed";
    setTimeout(() => { button.textContent = "Copy"; }, 1500);
  });

  window.renderMarkdown = (text) => md.render(text || "");
})();
