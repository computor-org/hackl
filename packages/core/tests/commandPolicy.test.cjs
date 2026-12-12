const assert = require("node:assert/strict");
const test = require("node:test");
const { classifyCommand } = require("../dist/commandPolicy.js");

const options = {
  workspaceRoot: process.platform === "win32" ? "C:\\repo" : "/repo",
  packageScripts: new Set(["test", "compile"]),
};

test("command policy auto-allows read-only git and declared npm scripts", () => {
  assert.equal(classifyCommand({ name: "run_command", cmd: "git", args: ["status"] }, options).decision, "allow");
  assert.equal(classifyCommand({ name: "run_command", cmd: "npm", args: ["test"] }, options).decision, "allow");
  assert.equal(classifyCommand({ name: "run_command", cmd: "npm", args: ["run", "compile"] }, options).decision, "allow");
});

test("command policy asks for unknown safe commands", () => {
  assert.equal(classifyCommand({ name: "run_command", cmd: "node", args: ["scripts/check.js"] }, options).decision, "ask");
});

test("command policy asks with a warning for risky commands and blocks only shell syntax", () => {
  const ask = (cmd, args) => classifyCommand({ name: "run_command", cmd, args }, options);
  for (const [cmd, args] of [["sudo", ["npm", "test"]], ["rm", ["-rf", "build"]], ["npm", ["install"]], ["git", ["clean", "-fd"]], ["git", ["reset", "--hard"]], ["curl", ["https://x"]]]) {
    const result = ask(cmd, args);
    assert.equal(result.decision, "ask", `${cmd} ${args.join(" ")}`);
    assert.equal(result.risky, true, `${cmd} ${args.join(" ")}`);
  }
  assert.equal(ask("npm", ["test", "&&", "rm", "-rf", "/"]).decision, "deny");
});

test("command policy asks with a warning for paths outside the workspace", () => {
  const outside = process.platform === "win32" ? "C:\\Windows" : "/tmp";
  for (const args of [[outside], ["../outside.js"]]) {
    const result = classifyCommand({ name: "run_command", cmd: "node", args }, options);
    assert.equal(result.decision, "ask");
    assert.equal(result.risky, true);
  }
});
test("read-only commands run without asking, build and test only inside the sandbox", () => {
  const run = (cmd, args, extra = {}) => classifyCommand({ name: "run_command", cmd, args }, { ...options, ...extra }).decision;
  assert.equal(run("ls", ["-la"]), "allow");
  assert.equal(run("rg", ["TODO", "src"]), "allow");
  assert.equal(run("rg", ["--pre", "evil", "x"]), "ask");
  assert.equal(run("find", ["src", "-name", "*.ts"]), "allow");
  assert.equal(run("find", ["src", "-delete"]), "ask");
  assert.equal(run("git", ["blame", "src/a.ts"]), "allow");
  assert.equal(run("git", ["branch", "-D", "x"]), "ask");
  assert.equal(run("make", ["-j4"]), "ask");
  assert.equal(run("make", ["-j4"], { sandboxed: true }), "allow");
  assert.equal(run("cargo", ["test"], { sandboxed: true }), "allow");
  assert.equal(run("python", ["-m", "pytest"], { sandboxed: true }), "allow");
  assert.equal(run("python", ["script.py"], { sandboxed: true }), "ask");
});

test("allowed prefixes cover tool plus subcommand, and risky commands too once the user allowed them", () => {
  const { commandPrefix } = require("../dist/commandPolicy.js");
  assert.equal(commandPrefix({ name: "run_command", cmd: "git", args: ["-C", "x", "push", "origin"] }), "git push");
  assert.equal(commandPrefix({ name: "run_command", cmd: "python3", args: ["a.py"] }), "python3");
  const allowedPrefixes = new Set(["git push", "rm"]);
  const run = (cmd, args) => classifyCommand({ name: "run_command", cmd, args }, { ...options, allowedPrefixes }).decision;
  assert.equal(run("git", ["push", "origin", "main"]), "allow");
  assert.equal(run("git", ["pull"]), "ask");
  assert.equal(run("rm", ["-rf", "build"]), "allow");
  assert.equal(run("npm", ["test", "&&", "ls"]), "deny");
});

test("git global options with values do not hide a destructive subcommand", () => {
  const result = classifyCommand({ name: "run_command", cmd: "git", args: ["-C", "sub", "reset", "--hard"] }, options);
  assert.equal(result.decision, "ask");
  assert.equal(result.risky, true);
});

test("commandLine quotes arguments the way a POSIX shell reads them", () => {
  const { commandLine } = require("../dist/commandPolicy.js");
  assert.equal(commandLine({ name: "run_command", cmd: "python3", args: ["-c", "print(1 + 1)"] }), "python3 -c 'print(1 + 1)'");
  assert.equal(commandLine({ name: "run_command", cmd: "echo", args: ["it's", "a.txt", ""] }), "echo 'it'\\''s' a.txt ''");
});
