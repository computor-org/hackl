#!/usr/bin/env node
// Fake `codex app-server`: answers one turn and then stays alive, as the real
// one does, so a client that never ends it would never exit either.
const readline = require("node:readline");
const send = (m) => process.stdout.write(JSON.stringify(m) + "\n");
if (process.argv.includes("--version")) {
  process.stdout.write("codex-cli 0.0.0\n");
  process.exit(0);
}
readline.createInterface({ input: process.stdin }).on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") send({ jsonrpc: "2.0", id: m.id, result: { userAgent: "fake" } });
  else if (m.method === "thread/start") send({ jsonrpc: "2.0", id: m.id, result: { thread: { id: "th" } } });
  else if (m.method === "turn/start") {
    send({ jsonrpc: "2.0", id: m.id, result: { turn: { id: "tu" } } });
    send({ jsonrpc: "2.0", method: "item/agentMessage/delta", params: { threadId: "th", delta: "Done." } });
    send({ jsonrpc: "2.0", method: "turn/completed", params: { threadId: "th" } });
  }
});
setInterval(() => {}, 1000);
