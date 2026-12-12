const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { runHacklPrompt, createNodeWorkspaceHost, readProjectInstructions } = require("../dist/index.js");

function workspaceWith(files) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-instr-"));
  fs.mkdirSync(path.join(root, ".git"));
  for (const [name, text] of Object.entries(files)) fs.writeFileSync(path.join(root, name), text);
  return root;
}

test("AGENTS.md wins over CLAUDE.md and arrives without line numbers", async () => {
  const root = workspaceWith({ "AGENTS.md": "Use tabs.\nRun make check.\n", "CLAUDE.md": "Use spaces.\n" });
  try {
    const found = await readProjectInstructions(createNodeWorkspaceHost(root));
    assert.equal(found.file, "AGENTS.md");
    assert.equal(found.text, "Use tabs.\nRun make check.");
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("CLAUDE.md is used when there is no AGENTS.md, and the model sees it", async () => {
  const root = workspaceWith({ "CLAUDE.md": "Answer in German.\n" });
  let seen = "";
  try {
    await runHacklPrompt({
      backend: { complete: async (messages) => { seen = messages.map((m) => m.content).join("\n"); return { content: "ok" }; } },
      workspace: createNodeWorkspaceHost(root),
      config: { maxToolFileChars: 4000, maxContextTokens: 8192, sandbox: { mode: "off" } },
    }, { prompt: "hi", contextText: "", mode: "ask" }, () => {});
    assert.match(seen, /project instructions \(CLAUDE\.md/);
    assert.match(seen, /Answer in German\./);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("no instruction file means no instruction section", async () => {
  const root = workspaceWith({ "README.md": "x\n" });
  try {
    assert.equal(await readProjectInstructions(createNodeWorkspaceHost(root)), undefined);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});
