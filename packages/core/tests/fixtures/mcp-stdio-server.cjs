// Fake MCP server over stdio: two pages of tools, an echo tool, and one ping to the client.
const readline = require("node:readline");
const send = (m) => process.stdout.write(JSON.stringify(m) + "\n");
process.stdout.write("server log line that is not JSON\n");
process.stderr.write("server log on stderr\n");
readline.createInterface({ input: process.stdin }).on("line", (line) => {
  const m = JSON.parse(line);
  if (m.method === "initialize") {
    send({ jsonrpc: "2.0", id: "srv-ping", method: "ping" });
    send({ jsonrpc: "2.0", id: m.id, result: { protocolVersion: m.params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: "fake", version: "1" } } });
  } else if (m.method === "tools/list") {
    const page2 = m.params.cursor === "p2";
    send({ jsonrpc: "2.0", id: m.id, result: page2 ? { tools: [{ name: "echo", inputSchema: { properties: { text: { type: "string" } }, required: ["text"] } }] } : { tools: [{ name: "first" }], nextCursor: "p2" } });
  } else if (m.method === "tools/call" && m.params.arguments.text === "slow") {
    setTimeout(() => send({ jsonrpc: "2.0", id: m.id, result: { content: [{ type: "text", text: "late" }] } }), 300);
  } else if (m.method === "tools/call") {
    send({ jsonrpc: "2.0", id: m.id, result: { content: [{ type: "text", text: `echo:${m.params.arguments.text}` }] } });
  } else if (m.id === "srv-ping") {
    process.stderr.write(m.result ? "" : "ping not answered\n");
  }
});
