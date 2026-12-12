const assert = require("node:assert/strict");
const test = require("node:test");
const { completionMode, fimWindow, multiLineSetting, shapeCompletion, shapeIsFinal, stopsAtNewline } = require("../dist/fimPolicy.js");
const { CompletionCache, cacheContext } = require("../dist/fimCache.js");
const { bestSnippet } = require("../dist/fimSnippets.js");

test("auto gives blocks after an opener or on an empty line and one line elsewhere", () => {
  assert.equal(completionMode("def area(r):", "", "auto"), "multi");
  assert.equal(completionMode("    ", "", "auto"), "multi");
  assert.equal(completionMode("function f() {", "}", "auto"), "multi");
  assert.equal(completionMode("    total = ", "", "auto"), "single");
  assert.equal(completionMode("    # compute the area:", "", "auto"), "single");
  assert.equal(completionMode("def area(r):", "", "off"), "single");
  assert.equal(completionMode("    total = ", "", "always"), "multi");
});

test("no request in the middle of a line that continues with code", () => {
  assert.equal(completionMode("print(", "value)", "auto"), "skip");
  assert.equal(completionMode("print(", ")", "auto"), "multi");
  assert.equal(completionMode("x = f(a", ");", "auto"), "single");
});

test("boolean settings from earlier versions keep their meaning", () => {
  assert.equal(multiLineSetting(true), "always");
  assert.equal(multiLineSetting(false), "off");
  assert.equal(multiLineSetting(undefined), "auto");
});

test("a block ends where its indentation ends and keeps its closing line", () => {
  const raw = " {\n  if (x) {\n    return 1;\n  }\n  return 0;\n}\n\nfunction other() {\n";
  const shaped = shapeCompletion(raw, { linePrefix: "function f(x)", suffix: "\n", mode: "multi" });
  assert.equal(shaped, " {\n  if (x) {\n    return 1;\n  }\n  return 0;\n}");
});

test("a Python body stops at the dedent to the next definition", () => {
  const raw = "\n    return 3.14159 * r * r\n\ndef volume(r):\n    return 4";
  assert.equal(shapeCompletion(raw, { linePrefix: "def area(r):", suffix: "", mode: "multi" }), "\n    return 3.14159 * r * r");
});

test("single-line mode after an opener shows the first body line instead of nothing", () => {
  assert.equal(stopsAtNewline("single", "def area(r):"), false);
  assert.equal(stopsAtNewline("single", "    total = "), true);
  assert.equal(shapeCompletion("\n    return r * r\n", { linePrefix: "def area(r):", suffix: "", mode: "single" }), "\n    return r * r");
  assert.equal(shapeCompletion("sum(xs)\nprint(total)", { linePrefix: "total = ", suffix: "", mode: "single" }), "sum(xs)");
});

test("lines the document already continues with are not suggested again", () => {
  const raw = "\n    a = 1\n    return a\n";
  assert.equal(shapeCompletion(raw, { linePrefix: "def f():", suffix: "\n    return a\n", mode: "multi" }), "\n    a = 1");
  assert.equal(shapeCompletion("return a", { linePrefix: "    ", suffix: "\n    return a\n", mode: "single" }), "");
});

test("a line repeated three times ends the block", () => {
  const raw = "\n    x += 1\n    x += 1\n    x += 1\n    x += 1";
  assert.equal(shapeCompletion(raw, { linePrefix: "while x < 9:", suffix: "", mode: "multi" }), "\n    x += 1\n    x += 1");
});

test("the prompt head stays the same while the cursor moves within an anchor block", () => {
  const lines = Array.from({ length: 400 }, (_, i) => `line ${i}`);
  const at = (line) => fimWindow((i) => lines[i], lines.length, line, 3);
  assert.equal(at(200).prefix.split("\n")[0], at(220).prefix.split("\n")[0]);
  assert.ok(at(200).prefix.split("\n").length >= 64);
  assert.match(at(200).suffix, /^e 200\nline 201/);
});

test("a long prefix is shortened by whole anchor blocks", () => {
  const lines = Array.from({ length: 300 }, () => "x".repeat(150));
  const window = fimWindow((i) => lines[i], lines.length, 250, 0);
  assert.ok(window.prefix.length <= 6000);
  assert.ok(window.prefix.startsWith("x"));
});

test("typing along a shown suggestion is answered from the cache", () => {
  const cache = new CompletionCache();
  const context = cacheContext("def f():\n    ret", "\nprint(f())");
  cache.remember(context, "    ret", "urn 42");
  assert.equal(cache.lookup(context, "    ret"), "urn 42");
  assert.equal(cache.lookup(context, "    retur"), "n 42");
  assert.equal(cache.lookup(context, "    return 4"), "2");
  assert.equal(cache.lookup(context, "    return 42"), undefined);
  assert.equal(cache.lookup(context, "    rex"), undefined);
  assert.equal(cache.lookup(cacheContext("def g():\n    ret", "\nprint(f())"), "    ret"), undefined);
});

test("the snippet of another file is the window sharing the most identifiers", () => {
  const other = [...Array.from({ length: 60 }, (_, i) => `noise_${i} = ${i}`), "def compute_area(radius):", "    return PI_CONSTANT * radius * radius"].join("\n");
  const snippet = bestSnippet("geometry.py", other, "area = compute_area(radius) * PI_CONSTANT");
  assert.match(snippet.text, /def compute_area/);
  assert.equal(bestSnippet("x.py", "nothing shared here", "area = compute_area(radius)"), undefined);
});

test("on an indented empty line the repeated indentation is removed", () => {
  const shaped = shapeCompletion("        counts[w] += 1\n    return counts", { linePrefix: "        ", previousLine: "    for w in words:", suffix: "", mode: "multi" }, true);
  assert.equal(shaped, "counts[w] += 1");
});

test("a model that rambles without an end shows one line, a block that ends by structure shows whole", () => {
  const context = { linePrefix: "        ", previousLine: "    for w in words:", suffix: "\n    return counts\n", mode: "multi" };
  const rambling = "counts[w] = counts.get(w, 0) + 1\n        print(counts)\n        print(w)\n        print(words)\n";
  assert.equal(shapeIsFinal(rambling, context, 2), true);
  assert.equal(shapeCompletion(rambling, context, false), "counts[w] = counts.get(w, 0) + 1");
  const ifElse = "if w in counts:\n            counts[w] += 1\n        else:\n            counts[w] = 1\n    return counts\n\ndef again():";
  assert.equal(shapeIsFinal(ifElse.slice(0, 40), context, 2), false);
  assert.equal(shapeCompletion(ifElse, context, false), "if w in counts:\n            counts[w] += 1\n        else:\n            counts[w] = 1");
});

test("a return at body level ends the block", () => {
  const context = { linePrefix: "    ", previousLine: "def area(r):", suffix: "\n\ndef main():\n", mode: "multi" };
  assert.equal(shapeCompletion("return 3.14 * r * r\n    print('junk')\n", context, false), "return 3.14 * r * r");
  assert.equal(shapeIsFinal("return 3.14 * r * r\n    print('junk')\n", context, 16), true);
});
