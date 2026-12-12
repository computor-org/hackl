const assert = require("node:assert/strict");
const EventEmitter = require("node:events");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { createWorkspaceToolRunner } = require("../dist/toolRunner.js");
const { clearSessionApprovals, loadAllowedCommands } = require("../dist/commandApprovals.js");
const { OutputBuffer } = require("../dist/commandOutput.js");

function workspace() {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-runner-"));
  fs.mkdirSync(path.join(root, ".git"));
  return { root, host: { root: () => root } };
}

function childStub(chunks, code) {
  const child = new EventEmitter();
  child.stdout = new EventEmitter();
  child.stderr = new EventEmitter();
  child.killed = false;
  child.exitCode = null;
  child.kill = () => { child.killed = true; };
  process.nextTick(() => {
    for (const [stream, text] of chunks) child[stream].emit("data", Buffer.isBuffer(text) ? text : Buffer.from(text));
    child.exitCode = code;
    child.emit("close", code);
  });
  return child;
}

function runner(options) {
  const { root, host } = workspace();
  const env = { XDG_CONFIG_HOME: path.join(root, ".config") };
  return { root, env, run: createWorkspaceToolRunner({ maxFileChars: 1000, allowCommands: true, sandbox: { mode: "off" },
    workspace: host, approvalsEnv: env, ...options }) };
}

test("run_command keeps the end of a long output, where test runners print the failures", async () => {
  const lines = Array.from({ length: 5000 }, (_, i) => `line ${i}\n`).join("");
  const { run } = runner({ spawnImpl: () => childStub([["stdout", lines], ["stderr", "FAILED test_parse\n"]], 1) });

  const result = await run({ name: "run_command", cmd: "ls" });

  assert.equal(result.ok, false);
  assert.match(result.content, /^exit 1 \(no sandbox\), \d+\.\d s, 5001 lines of output/);
  assert.match(result.content, /line 0\n/);
  assert.match(result.content, /characters cut/);
  assert.match(result.content, /FAILED test_parse\n?$/);
  assert.ok(result.content.length < 13000);
});

test("run_command decodes a UTF-8 character split across two chunks", async () => {
  const bytes = Buffer.from("grün\n");
  const { run } = runner({ spawnImpl: () => childStub([["stdout", bytes.subarray(0, 4)], ["stdout", bytes.subarray(4)]], 0) });

  const result = await run({ name: "run_command", cmd: "ls" });

  assert.match(result.content, /\ngrün$/);
});

test("OutputBuffer cuts the middle and keeps head and tail", () => {
  const buffer = new OutputBuffer(4, 4);
  buffer.append("abcdefgh");
  buffer.append("ij");
  assert.match(buffer.render(), /^abcd\n\[\.\.\. 2 characters cut/);
  assert.match(buffer.render(), /\nghij$/);
});

test("a session approval covers the command prefix for later runs and is not persisted", async () => {
  clearSessionApprovals();
  const asked = [];
  const { run, env } = runner({
    requestApproval: async (prompt) => { asked.push(prompt); return { approved: true, scope: "session" }; },
    spawnImpl: () => childStub([["stdout", "ok\n"]], 0),
  });

  assert.equal((await run({ name: "run_command", cmd: "python3", args: ["a.py"] })).ok, true);
  assert.equal((await run({ name: "run_command", cmd: "python3", args: ["b.py"] })).ok, true);

  assert.equal(asked.length, 1);
  assert.equal(asked[0].prefix, "python3");
  assert.deepEqual(loadAllowedCommands(env), []);
  clearSessionApprovals();
});

test("an always approval is written to the user config", async () => {
  clearSessionApprovals();
  const { run, env } = runner({
    requestApproval: async () => ({ approved: true, scope: "always" }),
    spawnImpl: () => childStub([], 0),
  });

  await run({ name: "run_command", cmd: "git", args: ["push"] });

  assert.deepEqual(loadAllowedCommands(env), ["git push"]);
  clearSessionApprovals();
});

test("a denied command never spawns", async () => {
  let spawns = 0;
  const { run } = runner({
    requestApproval: async () => false,
    spawnImpl: () => { spawns += 1; return childStub([], 0); },
  });

  const result = await run({ name: "run_command", cmd: "rm", args: ["-rf", "build"] });

  assert.deepEqual(result, { ok: false, content: "Command denied by user." });
  assert.equal(spawns, 0);
});

test("a chain of plain commands runs through the shell in agent mode, each command judged alone", async () => {
  const calls = [];
  const asked = [];
  const spawnImpl = (cmd, args, options) => { calls.push({ cmd, args, shell: options.shell }); return childStub([], 0); };
  const agent = runner({ spawnImpl, requestApproval: async (prompt) => { asked.push(prompt); return true; } });

  assert.equal((await agent.run({ name: "run_command", cmd: "ls src | head -5" })).ok, true);
  assert.deepEqual(calls.at(-1), { cmd: "ls src | head -5", args: [], shell: true });
  assert.equal(asked.length, 0);

  // A risky command anywhere in the line asks, with its own prefix.
  await agent.run({ name: "run_command", cmd: "ls", args: ["&&", "rm", "-rf", "build"] });
  assert.equal(asked.at(-1).prefix, "rm");
  assert.equal(asked.at(-1).risky, true);
  assert.match(asked.at(-1).detail, /^ls && rm -rf build/);

  for (const line of ["ls $(pwd)", "echo `id`", "make &", "cat <<EOF", "echo $HOME"]) {
    const result = await agent.run({ name: "run_command", cmd: line });
    assert.equal(result.ok, false, line);
    assert.match(result.content, /need Yolo mode/);
  }

  const yoloCalls = calls.length;
  const audit = [];
  const yolo = runner({ spawnImpl, yolo: true, auditCommand: (line) => audit.push(line) });
  assert.equal((await yolo.run({ name: "run_command", cmd: "ls $(pwd)" })).ok, true);
  assert.equal(calls.length, yoloCalls + 1);
  assert.match(audit[0], /^yolo run_command: ls \$\(pwd\)/);
});

test("a redirection out of the workspace asks with a warning", async () => {
  const asked = [];
  const { run } = runner({ requestApproval: async (prompt) => { asked.push(prompt); return false; }, spawnImpl: () => childStub([], 0) });
  const result = await run({ name: "run_command", cmd: "ls > /etc/listing" });
  assert.equal(result.content, "Command denied by user.");
  assert.equal(asked[0].risky, true);
  assert.match(asked[0].detail, /outside the workspace: \/etc\/listing/);
});

test("a command that outlives its timeout is killed and reported", async () => {
  let child;
  const { run } = runner({ spawnImpl: () => {
    child = new EventEmitter();
    child.stdout = new EventEmitter();
    child.stderr = new EventEmitter();
    child.killed = false;
    child.exitCode = null;
    child.kill = () => { child.killed = true; };
    return child;
  } });

  const result = await run({ name: "run_command", cmd: "ls", timeout_ms: 20 });

  assert.deepEqual(result, { ok: false, content: "Command timed out." });
  assert.equal(child.killed, true);
});

test("a command the sandbox stopped may run once outside it after the user agrees", async () => {
  const calls = [];
  const prompts = [];
  const { run } = runner({
    sandbox: { mode: "bwrap" },
    sandboxHost: { platform: "linux", tmpdir: "/tmp", homedir: "/nonexistent", exists: (file) => file === "/usr/bin/bwrap" || file === "/tmp" },
    requestApproval: async (prompt) => { prompts.push(prompt); return prompt.unsandboxed ? true : { approved: true, scope: "once" }; },
    spawnImpl: (cmd, args) => {
      calls.push(cmd);
      return cmd === "/usr/bin/bwrap"
        ? childStub([["stderr", "git@github.com: Permission denied (publickey).\n"]], 128)
        : childStub([["stdout", "pushed\n"]], 0);
    },
  });

  const result = await run({ name: "run_command", cmd: "git", args: ["push"] });

  assert.deepEqual(calls, ["/usr/bin/bwrap", "git"]);
  assert.equal(prompts.at(-1).title, "Run without the sandbox?");
  assert.equal(result.ok, true);
  assert.match(result.content, /^exit 0 \(no sandbox\)/);
});

test("a missing program is not mistaken for a sandbox denial", async () => {
  const prompts = [];
  const { run } = runner({
    sandbox: { mode: "bwrap" },
    sandboxHost: { platform: "linux", tmpdir: "/tmp", homedir: "/nonexistent", exists: (file) => file === "/usr/bin/bwrap" || file === "/tmp" },
    requestApproval: async (prompt) => { prompts.push(prompt); return true; },
    spawnImpl: () => childStub([["stderr", "bwrap: execvp frob: No such file or directory\n"]], 127),
  });

  await run({ name: "run_command", cmd: "frob" });

  assert.equal(prompts.some((prompt) => prompt.unsandboxed), false);
});
