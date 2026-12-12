const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { newSession, saveSession, listSessions, loadSession } = require("../dist/sessions.js");
const { parseArgs } = require("../dist/argparse.js");

test("sessions are saved per folder and listed newest first", async () => {
  const state = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-sessions-"));
  const env = { XDG_STATE_HOME: state };
  try {
    const a = newSession("/w/one", "agent", "qwen");
    a.history.push({ role: "user", content: "first" }, { role: "assistant", content: "done" });
    saveSession(a, env);
    await new Promise((r) => setTimeout(r, 5));
    const b = newSession("/w/one", "ask", "qwen");
    b.history.push({ role: "user", content: "second" });
    saveSession(b, env);
    saveSession(newSession("/w/two", "ask", "qwen"), env);
    assert.deepEqual(listSessions("/w/one", env).map((s) => s.id), [b.id, a.id]);
    assert.deepEqual(loadSession(a.id, env).history.map((m) => m.content), ["first", "done"]);
    assert.equal(loadSession("../../etc/passwd", env), undefined);
    const mode = fs.statSync(path.join(state, "hackl", "sessions", `${a.id}.json`)).mode & 0o777;
    assert.equal(mode, 0o600);
  } finally {
    fs.rmSync(state, { recursive: true, force: true });
  }
});

test("--resume takes a session id but leaves a prompt alone; --continue and -c continue", () => {
  assert.equal(parseArgs(["--resume", "2026-12-12-a1b2c3"]).resume, "2026-12-12-a1b2c3");
  const listing = parseArgs(["--resume", "fix the bug"]);
  assert.equal(listing.resume, "");
  assert.equal(listing.prompt, "fix the bug");
  assert.equal(parseArgs(["--resume=2026-12-12-a1b2c3"]).resume, "2026-12-12-a1b2c3");
  assert.equal(parseArgs(["-c", "go on"]).continueSession, true);
  assert.equal(parseArgs(["--continue"]).continueSession, true);
});
