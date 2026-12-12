const assert = require("node:assert/strict");
const test = require("node:test");
const { autocompleteStatusView } = require("../dist/shared.js");

test("nothing spins before the first suggestion, a model start shows its progress", () => {
  assert.doesNotMatch(autocompleteStatusView(true, undefined).text, /spin/);
  const starting = autocompleteStatusView(true, { state: "resolving", text: "Hackl AC", detail: "Starting the local model: Warming up · 7 of 16 steps" });
  assert.match(starting.text, /loading~spin.*starting model/);
  assert.equal(starting.tooltip, "Starting the local model: Warming up · 7 of 16 steps");
  const ready = autocompleteStatusView(true, { state: "ready", text: "hackl/qwen4-35b-a3b-iq4", detail: "Inline autocomplete is on." });
  assert.doesNotMatch(ready.text, /spin/);
  assert.equal(autocompleteStatusView(true, { state: "unavailable", text: "Hackl AC", detail: "No server." }).warning, true);
});
