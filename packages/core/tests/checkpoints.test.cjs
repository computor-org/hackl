const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { createCheckpointStore, undoLastTurn } = require("../dist/checkpoints.js");

function setup() {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-cp-"));
  const root = path.join(base, "work");
  fs.mkdirSync(path.join(root, "src"), { recursive: true });
  fs.writeFileSync(path.join(root, "src", "a.py"), "x = 1\n");
  fs.writeFileSync(path.join(root, ".gitignore"), "build/\n");
  fs.mkdirSync(path.join(root, "build"));
  fs.writeFileSync(path.join(root, "build", "out.o"), "binary");
  return { base, root, env: { XDG_RUNTIME_DIR: path.join(base, "run") } };
}

test("undo restores changed files, removes created ones and leaves ignored files alone", async () => {
  const { base, root, env } = setup();
  try {
    const store = createCheckpointStore(root, "change a.py", env);
    await store.beforeChange();
    await store.beforeChange();
    fs.writeFileSync(path.join(root, "src", "a.py"), "x = 2\n");
    fs.writeFileSync(path.join(root, "src", "new.py"), "y = 1\n");
    fs.writeFileSync(path.join(root, "build", "out.o"), "rebuilt");

    const result = await undoLastTurn(root, env);

    assert.equal(result.ok, true);
    assert.match(result.message, /Undid the turn "change a.py": restored 2 files/);
    assert.equal(fs.readFileSync(path.join(root, "src", "a.py"), "utf8"), "x = 1\n");
    assert.equal(fs.existsSync(path.join(root, "src", "new.py")), false);
    assert.equal(fs.readFileSync(path.join(root, "build", "out.o"), "utf8"), "rebuilt");
    assert.equal(fs.existsSync(path.join(root, ".git")), false);
    assert.match((await undoLastTurn(root, env)).message, /Nothing to undo/);
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});

test("each turn is undone in reverse order", async () => {
  const { base, root, env } = setup();
  try {
    await createCheckpointStore(root, "first", env).beforeChange();
    fs.writeFileSync(path.join(root, "src", "a.py"), "x = 2\n");
    await createCheckpointStore(root, "second", env).beforeChange();
    fs.writeFileSync(path.join(root, "src", "a.py"), "x = 3\n");

    await undoLastTurn(root, env);
    assert.equal(fs.readFileSync(path.join(root, "src", "a.py"), "utf8"), "x = 2\n");
    await undoLastTurn(root, env);
    assert.equal(fs.readFileSync(path.join(root, "src", "a.py"), "utf8"), "x = 1\n");
  } finally {
    fs.rmSync(base, { recursive: true, force: true });
  }
});
