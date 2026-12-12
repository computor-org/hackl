const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { spawnSync } = require("node:child_process");
const { sandboxCommand, resolveMode, seatbeltProfile, NODE_SANDBOX_HOST } = require("../dist/sandbox.js");

const fakeHost = (platform, files = []) => ({ platform, tmpdir: "/tmp", homedir: "/home/u", exists: (f) => files.includes(f) || f === "/w" || f === "/tmp" });

test("auto picks bwrap on Linux, Seatbelt on macOS, the wrapper when configured, else off", () => {
  assert.equal(resolveMode({ mode: "auto" }, fakeHost("linux", ["/usr/bin/bwrap"])), "bwrap");
  assert.equal(resolveMode({ mode: "auto" }, fakeHost("linux")), "off");
  assert.equal(resolveMode({ mode: "auto" }, fakeHost("darwin", ["/usr/bin/sandbox-exec"])), "seatbelt");
  assert.equal(resolveMode({ mode: "auto" }, fakeHost("win32")), "off");
  assert.equal(resolveMode({ mode: "auto", wrapper: ["wsl.exe"] }, fakeHost("win32")), "wrapper");
});

test("the wrapper substitutes the workspace and runs shell lines through /bin/sh", () => {
  const wsl = sandboxCommand("npm test && echo ok", [], true, "C:\\work\\repo", { mode: "wrapper", wrapper: ["wsl.exe", "--cd", "{cwd}", "-e"] }, fakeHost("win32"));
  assert.deepEqual([wsl.command, ...wsl.args], ["wsl.exe", "--cd", "C:\\work\\repo", "-e", "/bin/sh", "-c", "npm test && echo ok"]);
  assert.equal(wsl.shell, false);
  // A shell line split into cmd and args runs whole, as spawn with shell: true did.
  const split = sandboxCommand("echo", ["hi", "&&", "echo", "done"], true, "/w", { mode: "bwrap" }, fakeHost("linux", ["/usr/bin/bwrap"]));
  assert.deepEqual(split.args.slice(-3), ["/bin/sh", "-c", "echo hi && echo done"]);
  const incus = sandboxCommand("make", ["-j4"], false, "/w", { mode: "wrapper", wrapper: ["incus", "exec", "ai", "--cwd", "{cwd}", "--"] }, fakeHost("linux"));
  assert.deepEqual([incus.command, ...incus.args], ["incus", "exec", "ai", "--cwd", "/w", "--", "make", "-j4"]);
  assert.throws(() => sandboxCommand("ls", [], false, "/w", { mode: "wrapper" }, fakeHost("linux")), /needs a wrapper command/);
});

test("the Seatbelt profile denies writes before granting the workspace and blocks the network on request", () => {
  const profile = seatbeltProfile(["/w", "/tmp"], false);
  assert.ok(profile.indexOf('(deny file-write* (subpath "/"))') < profile.indexOf('(allow file-write* (subpath "/w"))'));
  assert.match(profile, /\(allow file-write\* \(subpath "\/private\/tmp"\)\)/);
  assert.match(profile, /\(deny network\*\)/);
  assert.doesNotMatch(seatbeltProfile(["/w"], true), /deny network/);
});

function run(cwd, config, shellLine) {
  const wrapped = sandboxCommand(shellLine, [], true, cwd, config, NODE_SANDBOX_HOST);
  return spawnSync(wrapped.command, wrapped.args, { cwd, encoding: "utf8", timeout: 20000 });
}

const native = resolveMode({ mode: "auto" }, NODE_SANDBOX_HOST);
test(`native sandbox (${native}) confines writes to the workspace`, { skip: native === "off" }, () => {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-sb-"));
  const outside = fs.mkdtempSync(path.join(os.homedir(), ".hackl-sb-outside-"));
  try {
    assert.equal(run(work, { mode: "auto" }, "echo in > inside.txt").status, 0);
    assert.equal(fs.readFileSync(path.join(work, "inside.txt"), "utf8"), "in\n");
    const denied = run(work, { mode: "auto" }, `echo out > ${outside}/escape.txt`);
    assert.notEqual(denied.status, 0);
    assert.equal(fs.existsSync(path.join(outside, "escape.txt")), false);
    assert.equal(run(work, { mode: "auto" }, `cat ${path.join(work, "inside.txt")} >/dev/null`).status, 0);
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
    fs.rmSync(outside, { recursive: true, force: true });
  }
});

test(`native sandbox (${native}) blocks outbound connections when the network is off`, { skip: native === "off" }, () => {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-sb-"));
  try {
    const probe = `${process.execPath} -e "require('net').connect(443,'1.1.1.1').on('connect',()=>process.exit(0)).on('error',()=>process.exit(3))"`;
    assert.equal(run(work, { mode: "auto", network: false }, probe).status, 3);
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
  }
});

test(`native sandbox (${native}) keeps git hooks read-only and credentials unreadable`, { skip: native === "off" }, () => {
  const work = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-sb-"));
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-home-"));
  try {
    fs.mkdirSync(path.join(work, ".git", "hooks"), { recursive: true });
    fs.mkdirSync(path.join(home, ".ssh"));
    fs.writeFileSync(path.join(home, ".ssh", "id_ed25519"), "SECRET");
    fs.writeFileSync(path.join(home, ".netrc"), "machine x password SECRET");
    const host = { ...NODE_SANDBOX_HOST, homedir: home };
    const sh = (line) => {
      const wrapped = sandboxCommand(line, [], true, work, { mode: "auto" }, host);
      return spawnSync(wrapped.command, wrapped.args, { cwd: work, encoding: "utf8", timeout: 20000 });
    };
    assert.notEqual(sh("echo evil > .git/hooks/pre-commit").status, 0);
    assert.equal(fs.existsSync(path.join(work, ".git", "hooks", "pre-commit")), false);
    assert.equal(sh("echo fine > .git/HEAD.test").status, 0);
    assert.doesNotMatch(sh(`cat ${home}/.ssh/id_ed25519 ${home}/.netrc`).stdout, /SECRET/);
  } finally {
    fs.rmSync(work, { recursive: true, force: true });
    fs.rmSync(home, { recursive: true, force: true });
  }
});
