const assert = require("node:assert/strict");
const test = require("node:test");

const { targetRevealLocation } = require("../dist/shared.js");

test("targetRevealLocation opens source ranges and revealable staged files", () => {
  assert.deepEqual(
    targetRevealLocation({
      id: "src-1",
      kind: "source-range",
      uri: "file:///repo/a.ts",
      startLine: 3,
      endLine: 6,
    }),
    { uri: "file:///repo/a.ts", startLine: 3, endLine: 6 },
  );
  assert.deepEqual(
    targetRevealLocation({
      id: "staged-1",
      kind: "staged-changes",
      workspaceRoot: "/repo",
      files: ["src/a.ts", "src/b.ts"],
      metadata: { revealFiles: ["src/a.ts", "src/b.ts"] },
    }),
    { uri: "file:///repo/src/a.ts" },
  );
  assert.deepEqual(
    targetRevealLocation({
      id: "staged-space",
      kind: "staged-changes",
      workspaceRoot: "/repo",
      files: ["src/file with space.ts"],
      metadata: { revealFiles: ["src/file with space.ts"] },
    }),
    { uri: "file:///repo/src/file%20with%20space.ts" },
  );
  assert.deepEqual(
    targetRevealLocation({
      id: "staged-rename",
      kind: "staged-changes",
      workspaceRoot: "/repo",
      files: ["src/new.ts"],
      metadata: { revealFiles: ["src/new.ts"] },
    }),
    { uri: "file:///repo/src/new.ts" },
  );
  assert.equal(
    targetRevealLocation({
      id: "staged-delete",
      kind: "staged-changes",
      workspaceRoot: "/repo",
      files: ["src/deleted.ts"],
      metadata: { revealFiles: [] },
    }),
    undefined,
  );
  assert.equal(
    targetRevealLocation({
      id: "commit-1",
      kind: "commit",
      workspaceRoot: "/repo",
      files: [],
    }),
    undefined,
  );
});
