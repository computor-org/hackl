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

function agentAnswering(answer, asked) {
  const agent = new HacklAgent({});
  agent.turns.set("s1", { request: { requestApproval: async (prompt) => { asked.push(prompt); return answer; } }, calls: new Map() });
  return agent;
}

const options = [
  { optionId: "once", name: "Allow once", kind: "allow_once" },
  { optionId: "session", name: "Allow \"git branch\" for this session", kind: "allow_always" },
  { optionId: "always", name: "Always allow \"git branch\"", kind: "allow_always" },
  { optionId: "reject", name: "Deny", kind: "reject_once" },
];

test("the permission prompt shows the binary's structured request", async () => {
  const asked = [];
  const agent = agentAnswering({ approved: true, scope: "session" }, asked);
  const result = await agent.permission({
    sessionId: "s1",
    toolCall: { toolCallId: "c1", title: "Run command?\ngit branch -D topic" },
    options,
    _meta: { hackl: { title: "Run command?", detail: "git branch -D topic", approveLabel: "Run", denyLabel: "Deny", prefix: "git branch", risky: true, scopes: ["once", "session", "always"] } },
  });
  assert.deepEqual(asked, [{ title: "Run command?", detail: "git branch -D topic", approveLabel: "Run", denyLabel: "Deny", prefix: "git branch", risky: true, scopes: ["once", "session", "always"] }]);
  assert.deepEqual(result, { outcome: { outcome: "selected", optionId: "session" } });
});

test("a denied permission selects the reject option", async () => {
  const agent = agentAnswering(false, []);
  const result = await agent.permission({ sessionId: "s1", toolCall: { title: "Edit?" }, options, _meta: { hackl: { title: "Edit?" } } });
  assert.deepEqual(result, { outcome: { outcome: "selected", optionId: "reject" } });
});
