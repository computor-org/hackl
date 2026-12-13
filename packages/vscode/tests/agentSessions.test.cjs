const assert = require("node:assert/strict");
const test = require("node:test");
const Module = require("node:module");

const originalLoad = Module._load;
Module._load = function load(request, parent, isMain) {
  if (request === "vscode") return { EventEmitter: class { event() {} fire() {} dispose() {} } };
  return originalLoad.call(this, request, parent, isMain);
};
const { HacklAgent } = require("../dist/hackl.js");
Module._load = originalLoad;

// A connection to a binary that knows the saved sessions in `saved`.
function binary(saved, calls) {
  return {
    dispose() {},
    request: async (method, params) => {
      calls.push(method);
      if (method === "session/new") return { sessionId: "new-1" };
      if (method === "session/load") {
        if (!saved.includes(params.sessionId)) throw new Error("no saved session");
        return {};
      }
      if (method === "_hackl/history") return { history: [{ role: "user", content: "q" }] };
      return {};
    },
  };
}

test("a restarted binary continues the folder's saved conversation", async () => {
  const agent = new HacklAgent({ settings: () => ({}) });
  const calls = [];
  agent.rpc = binary([], calls);
  assert.equal(await agent.session("/w"), "new-1");
  agent.restart();
  agent.rpc = binary(["new-1"], calls);
  assert.deepEqual(await agent.history("/w"), [{ role: "user", content: "q" }]);
  assert.deepEqual(calls, ["session/new", "session/load", "_hackl/history"]);
});

test("an unsaved conversation starts afresh after a restart, and clear forgets it", async () => {
  const agent = new HacklAgent({ settings: () => ({}) });
  const calls = [];
  agent.rpc = binary([], calls);
  await agent.session("/w");
  agent.restart();
  agent.rpc = binary([], calls);
  assert.equal(await agent.session("/w"), "new-1");
  await agent.clear("/w");
  assert.deepEqual(await agent.history("/w"), []);
  assert.deepEqual(calls, ["session/new", "session/load", "session/new", "_hackl/close"]);
});
