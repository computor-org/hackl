const assert = require("node:assert/strict");
const test = require("node:test");
const { applyTextEdits, editSummary } = require("../dist/textEdits.js");

const PY = "def f(a):\n    if a:\n        return 1\n    return 2\n";

function apply(text, old_text, new_text) {
  return applyTextEdits(text, [{ old_text, new_text }]);
}

test("a hunk with trailing spaces matches whole lines", () => {
  const result = apply(PY, "    if a:  \n        return 1   \n", "    if a:\n        return 3\n");
  assert.equal(result.text, "def f(a):\n    if a:\n        return 3\n    return 2\n");
  assert.deepEqual(result.kinds, ["trailing-space"]);
});

test("a hunk written without the file's indentation is re-indented into place", () => {
  const result = apply(PY, "if a:\n    return 1\n", "if a:\n    log(a)\n    return 1\n");
  assert.equal(result.text, "def f(a):\n    if a:\n        log(a)\n        return 1\n    return 2\n");
  assert.deepEqual(result.kinds, ["indent"]);
});

test("a hunk indented deeper than the file loses the extra indentation", () => {
  const result = apply(PY, "        if a:\n            return 1", "        if not a:\n            return 1");
  assert.equal(result.text, "def f(a):\n    if not a:\n        return 1\n    return 2\n");
});

test("lines that differ in indentation by different amounts are not one shift", () => {
  const result = apply(PY, "if a:\nreturn 1\n", "x");
  assert.equal(result.ok, false);
});

test("curly quotes and dashes in the hunk match ASCII in the file", () => {
  const result = apply('msg = "it\'s - ok"\n', "msg = \u201cit\u2019s \u2013 ok\u201d", 'msg = "fine"');
  assert.equal(result.text, 'msg = "fine"\n');
  assert.deepEqual(result.kinds, ["punctuation"]);
});

test("read_file line numbers copied into the hunk are removed", () => {
  const result = apply(PY, "2:     if a:\n3:         return 1", "2:     if a:\n3:         return 0");
  assert.equal(result.text, "def f(a):\n    if a:\n        return 0\n    return 2\n");
  assert.deepEqual(result.kinds, ["line-numbers"]);
});

test("CRLF files keep their line endings", () => {
  const text = "a\r\n  b\r\n  c\r\n";
  const result = apply(text, "b\nc", "b\nB\nc");
  assert.equal(result.text, "a\r\n  b\r\n  B\r\n  c\r\n");
});

test("an ambiguous whitespace-insensitive match is refused", () => {
  const result = apply("  x = 1\n    x = 1\n", "x = 1", "x = 2");
  assert.equal(result.ok, false);
  assert.match(result.error, /several places/);
});

test("a miss names the closest lines with numbers", () => {
  const result = apply(PY, "    if a:\n        return 7\n    return 2", "x");
  assert.equal(result.ok, false);
  assert.match(result.error, /closest lines in the file are:\n1: def f\(a\):\n2:     if a:/);
});

test("a miss says when new_text is already there", () => {
  const result = apply(PY, "return 9", "return 2");
  assert.match(result.error, /already in the file/);
});

test("the summary tells the model which hunks needed fuzzy matching", () => {
  assert.equal(editSummary("a.py", ["exact"]), "Replaced text in a.py.");
  assert.equal(editSummary("a.py", ["exact", "indent"]),
    "Applied 2 edits in a.py. Edit 2 matched ignoring indentation; new_text was re-indented to match.");
});
