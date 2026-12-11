const assert = require("node:assert/strict");
const test = require("node:test");
const { runHacklPrompt, parsePrivatePaths, privatePathFor } = require("../dist/index.js");

test("private paths expand ~ and match the folder and everything below it", () => {
  const paths = parsePrivatePaths(["~/Dropbox", "/srv/secret", 3, ""], "/home/u");
  assert.deepEqual(paths, ["/home/u/Dropbox", "/srv/secret"]);
  assert.equal(privatePathFor("/home/u/Dropbox/notes", paths), "/home/u/Dropbox");
  assert.equal(privatePathFor("/home/u/Dropbox", paths), "/home/u/Dropbox");
  assert.equal(privatePathFor("/home/u/DropboxOther", paths), undefined);
  assert.equal(privatePathFor("/home/u/code", paths), undefined);
});

function deps(remoteBackend, calls) {
  return {
    backend: { complete: async () => { calls.push("model"); return { content: "answer" }; } },
    workspace: { root: () => "/home/u/Dropbox/notes", readFile: async () => ({ ok: false, content: "" }), searchFiles: async () => ({ ok: false, content: "" }), replaceText: async () => ({ ok: false, content: "" }), createFile: async () => ({ ok: false, content: "" }) },
    config: { maxToolFileChars: 1000, maxContextTokens: 8192, remoteBackend, privatePaths: ["/home/u/Dropbox"], sandbox: { mode: "off" } },
  };
}

test("a remote model is refused in a private workspace before any request leaves", async () => {
  const calls = [];
  const events = [];
  const answer = await runHacklPrompt(deps(true, calls), { prompt: "summarise", contextText: "", mode: "ask" }, (e) => events.push(e));
  assert.equal(calls.length, 0);
  assert.match(answer.content, /private path \/home\/u\/Dropbox/);
  assert.equal(events[0].type, "error");
});

test("a local model may work in a private workspace", async () => {
  const calls = [];
  const answer = await runHacklPrompt(deps(false, calls), { prompt: "summarise", contextText: "", mode: "ask" }, () => {});
  assert.ok(calls.length >= 1);
  assert.doesNotMatch(answer.content, /private path/);
});
