const assert = require("node:assert/strict");
const test = require("node:test");

const { BasketService, truncate, describeTarget } = require("../dist/basket.js");

function makeSourceTarget(overrides = {}) {
  return {
    id: overrides.id || "src-1",
    addedAt: 1,
    kind: "source-range",
    uri: overrides.uri || "file:///a.ts",
    languageId: "typescript",
    relativePath: "a.ts",
    startLine: overrides.startLine || 1,
    startCharacter: 1,
    endLine: overrides.endLine || 5,
    endCharacter: 1,
    text: "x",
    truncated: false,
  };
}

test("BasketService dedupes identical source-range targets", () => {
  const basket = new BasketService();
  basket.add(makeSourceTarget());
  basket.add(makeSourceTarget());
  assert.equal(basket.list().length, 1);
  basket.add(makeSourceTarget({ id: "src-2", startLine: 10, endLine: 20 }));
  assert.equal(basket.list().length, 2);
});

test("BasketService remove and clear fire change events", () => {
  const basket = new BasketService();
  const events = [];
  basket.onDidChange((snap) => events.push(snap.targets.length));
  basket.add(makeSourceTarget());
  basket.add(makeSourceTarget({ id: "src-2", startLine: 10, endLine: 20 }));
  basket.remove("src-2");
  basket.clear();
  assert.deepEqual(events, [1, 2, 1, 0]);
});

test("truncate caps text and flags truncation", () => {
  assert.deepEqual(truncate("abc", 10), { text: "abc", truncated: false });
  const big = "x".repeat(20);
  assert.deepEqual(truncate(big, 5), { text: "xxxxx", truncated: true });
});

test("describeTarget produces compact labels", () => {
  assert.equal(describeTarget(makeSourceTarget()), "a.ts:1-5");
  assert.equal(
    describeTarget({
      id: "staged-1",
      addedAt: 0,
      kind: "staged-changes",
      workspaceRoot: "/r",
      files: ["a.ts", "b.ts"],
      diff: "",
      diffTruncated: true,
    }),
    "staged diff: 2 files (truncated)",
  );
  assert.equal(
    describeTarget({
      id: "commit-1",
      addedAt: 0,
      kind: "commit",
      workspaceRoot: "/r",
      sha: "deadbeefcafe",
      subject: "fix x",
      files: ["a"],
      diff: "",
      diffTruncated: true,
    }),
    "commit deadbee fix x (diff truncated)",
  );
});
