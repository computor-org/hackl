const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { runHacklPrompt, createNodeWorkspaceHost, readInstructions } = require("../dist/index.js");

function tree(files) {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-instr-"));
  for (const [name, text] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(base, name)), { recursive: true });
    if (text !== null) fs.writeFileSync(path.join(base, name), text);
  }
  return base;
}

test("user instructions come first, then the project's from the repository root down", () => {
  const base = tree({
    "home/.codex/AGENTS.md": "Sign as Chris.\n",
    "repo/.git/HEAD": "ref\n",
    "repo/AGENTS.md": "Use tabs.\n",
    "repo/CLAUDE.md": "Use spaces.\n",
    "repo/pkg/AGENTS.md": "Run make check.\n",
  });
  try {
    const files = readInstructions(path.join(base, "repo", "pkg"), { XDG_CONFIG_HOME: path.join(base, "cfg") }, path.join(base, "home"));
    assert.deepEqual(files.map((file) => [file.label, file.text]), [
      ["your instructions (~/.codex/AGENTS.md)", "Sign as Chris."],
      ["project instructions (../AGENTS.md)", "Use tabs."],
      ["project instructions (AGENTS.md)", "Run make check."],
    ].map(([label, text]) => [label.replace("../AGENTS.md", path.join(base, "repo", "AGENTS.md")), text]));
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});

test("Hackl's own user file wins over the other agents' files", () => {
  const base = tree({ "cfg/hackl/AGENTS.md": "Hackl rules.\n", "home/.claude/CLAUDE.md": "Claude rules.\n", "work/x": "" });
  try {
    const files = readInstructions(path.join(base, "work"), { XDG_CONFIG_HOME: path.join(base, "cfg") }, path.join(base, "home"));
    assert.deepEqual(files.map((file) => file.text), ["Hackl rules."]);
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});

test("CLAUDE.md is used when there is no AGENTS.md, and the model sees it", async () => {
  const root = tree({ ".git/HEAD": "ref\n", "CLAUDE.md": "Answer in German.\n" });
  let seen = "";
  try {
    await runHacklPrompt({
      backend: { complete: async (messages) => { seen = messages.map((m) => m.content).join("\n"); return { content: "ok" }; } },
      workspace: createNodeWorkspaceHost(root),
      config: { maxToolFileChars: 4000, maxContextTokens: 8192, sandbox: { mode: "off" } },
    }, { prompt: "hi", contextText: "", mode: "ask" }, () => {});
    assert.match(seen, /project instructions \(CLAUDE\.md\)/);
    assert.match(seen, /Answer in German\./);
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
});

test("no instruction file means no instruction section", () => {
  const base = tree({ "repo/.git/HEAD": "ref\n", "repo/README.md": "x\n", "home/x": "" });
  try {
    assert.deepEqual(readInstructions(path.join(base, "repo"), { XDG_CONFIG_HOME: path.join(base, "cfg") }, path.join(base, "home")), []);
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});
