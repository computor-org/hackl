// Markdown with $...$ and $$...$$ math. html: false is the XSS contract for
// every innerHTML sink in main.js; math goes to KaTeX with trust off.
"use strict";
(function () {
  const md = window.markdownit({ html: false, linkify: true, breaks: false });

  function renderMath(source, displayMode) {
    return window.katex.renderToString(source, { displayMode, throwOnError: false, strict: false, trust: false });
  }

  md.inline.ruler.before("escape", "math_inline", (state, silent) => {
    if (state.src.charCodeAt(state.pos) !== 0x24) return false;
    const start = state.pos + 1;
    const end = state.src.indexOf("$", start);
    if (end < 0 || end === start) return false;
    if (!silent) state.push("math_inline", "math", 0).content = state.src.slice(start, end);
    state.pos = end + 1;
    return true;
  });

  function pushBlock(state, startLine, nextLine, content, silent) {
    if (!silent) {
      const token = state.push("math_block", "math", 0);
      token.block = true;
      token.content = content.trim();
      token.map = [startLine, nextLine];
    }
    state.line = nextLine;
    return true;
  }

  md.block.ruler.before("fence", "math_block", (state, startLine, endLine, silent) => {
    let pos = state.bMarks[startLine] + state.tShift[startLine];
    let max = state.eMarks[startLine];
    if (state.src.slice(pos, pos + 2) !== "$$") return false;
    const first = state.src.slice(pos + 2, max);
    if (first.trim().endsWith("$$")) return pushBlock(state, startLine, startLine + 1, first.trim().slice(0, -2), silent);
    const lines = [first];
    for (let next = startLine + 1; next < endLine; next++) {
      pos = state.bMarks[next] + state.tShift[next];
      max = state.eMarks[next];
      const line = state.src.slice(pos, max);
      if (line.trim() === "$$") return pushBlock(state, startLine, next + 1, lines.join("\n"), silent);
      lines.push(line);
    }
    return false;
  }, { alt: ["paragraph", "reference", "blockquote"] });

  md.renderer.rules.math_inline = (tokens, idx) => renderMath(tokens[idx].content, false);
  md.renderer.rules.math_block = (tokens, idx) => renderMath(tokens[idx].content, true);

  window.renderMarkdown = (text) => md.render(text || "");
})();
