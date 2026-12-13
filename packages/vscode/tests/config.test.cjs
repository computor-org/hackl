const assert = require("node:assert/strict");
const test = require("node:test");
const Module = require("node:module");

const originalLoad = Module._load;
Module._load = function load(request, parent, isMain) {
  if (request === "vscode") return {};
  return originalLoad.call(this, request, parent, isMain);
};
const { agentSettings } = require("../dist/config.js");
Module._load = originalLoad;

// A configuration whose `user` values the user set; everything else is a default.
function configuration(user) {
  const defaults = { maxToolCalls: 128, enableThinking: true, reasoningEffort: "medium", "codex.command": "codex", mcp: {} };
  return {
    get: (key, fallback) => (key in user ? user[key] : key in defaults ? defaults[key] : fallback),
    inspect: (key) => ({ defaultValue: defaults[key], globalValue: user[key] }),
  };
}

test("unset settings are left to the hackl config file", () => {
  assert.deepEqual(agentSettings(configuration({})), {});
});

test("user-set settings override the hackl config file", () => {
  const settings = agentSettings(configuration({
    maxToolCalls: 7,
    enableThinking: false,
    "codex.command": " /opt/codex ",
    "sandbox.mode": "off",
  }));
  assert.deepEqual(settings, { maxToolCalls: 7, enableThinking: false, codexCommand: "/opt/codex", sandbox: { mode: "off" } });
});
