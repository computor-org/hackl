const assert = require("node:assert/strict");
const http = require("node:http");
const path = require("node:path");
const test = require("node:test");
const { createMcpManager } = require("../dist/mcp/manager.js");

test("stdio MCP server: tools from every page, tool call, log lines on stdout ignored", async () => {
  const mcp = createMcpManager();
  await mcp.connectAll({ fake: { type: "local", command: [process.execPath, path.join(__dirname, "fixtures", "mcp-stdio-server.cjs")] } });
  assert.deepEqual(mcp.status(), [{ name: "fake", state: "connected", toolCount: 2, error: undefined }]);
  assert.deepEqual(mcp.tools().map((t) => [t.name, t.inputHint]), [["mcp__fake__first", "no parameters"], ["mcp__fake__echo", "text: string"]]);
  assert.deepEqual(await mcp.callTool("mcp__fake__echo", { text: "hi" }), { ok: true, content: "echo:hi" });
  await mcp.close();
});

test("stdio MCP server that does not exist is reported as failed", async () => {
  const mcp = createMcpManager();
  await mcp.connectAll({ gone: { type: "local", command: ["/nonexistent/mcp-server"] } });
  assert.equal(mcp.status()[0].state, "failed");
  await mcp.close();
});

test("Streamable HTTP MCP server: session id, SSE answers, JSON answers and headers", async () => {
  const seen = [];
  const server = http.createServer((req, res) => {
    let body = "";
    req.on("data", (c) => { body += c; });
    req.on("end", () => {
      if (req.method === "DELETE") { seen.push(["DELETE", req.headers["mcp-session-id"]]); res.end(); return; }
      const m = JSON.parse(body);
      seen.push([m.method, req.headers["mcp-session-id"], req.headers.authorization, req.headers["mcp-protocol-version"]]);
      if (m.method === "initialize") {
        res.writeHead(200, { "Content-Type": "text/event-stream", "Mcp-Session-Id": "s1" });
        res.end(`event: message\ndata: ${JSON.stringify({ jsonrpc: "2.0", id: m.id, result: { protocolVersion: "2025-06-18", capabilities: {} } })}\n\n`);
      } else if (m.method === "notifications/initialized") {
        res.writeHead(202); res.end();
      } else if (m.method === "tools/list") {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ jsonrpc: "2.0", id: m.id, result: { tools: [{ name: "add" }] } }));
      } else {
        res.writeHead(200, { "Content-Type": "application/json" });
        res.end(JSON.stringify({ jsonrpc: "2.0", id: m.id, result: { content: [{ type: "text", text: "3" }], isError: false } }));
      }
    });
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const url = `http://127.0.0.1:${server.address().port}/mcp`;
  const mcp = createMcpManager();
  await mcp.connectAll({ remote: { type: "remote", url, headers: { Authorization: "Bearer k" } } });
  assert.deepEqual(await mcp.callTool("mcp__remote__add", { a: 1, b: 2 }), { ok: true, content: "3" });
  await mcp.close();
  server.close();
  assert.deepEqual(seen, [
    ["initialize", undefined, "Bearer k", undefined],
    ["notifications/initialized", "s1", "Bearer k", undefined],
    ["tools/list", "s1", "Bearer k", "2025-06-18"],
    ["tools/call", "s1", "Bearer k", "2025-06-18"],
    ["DELETE", "s1"],
  ]);
});

test("a server's timeout in milliseconds bounds its tool calls", async () => {
  const mcp = createMcpManager();
  await mcp.connectAll({ fake: { type: "local", timeout: 100, command: [process.execPath, path.join(__dirname, "fixtures", "mcp-stdio-server.cjs")] } });
  const result = await mcp.callTool("mcp__fake__echo", { text: "slow" });
  assert.equal(result.ok, false);
  assert.match(result.content, /timed out after 0\.1 s/);
  await mcp.close();
});

test("a stdio server's log on stderr stays out of Hackl's own output", () => {
  const { spawnSync } = require("node:child_process");
  const script = `const { createMcpManager } = require(${JSON.stringify(path.join(__dirname, "..", "dist", "mcp", "manager.js"))});
    (async () => { const m = createMcpManager(); await m.connectAll({ f: { type: "local", command: [process.execPath, ${JSON.stringify(path.join(__dirname, "fixtures", "mcp-stdio-server.cjs"))}] } }); await m.close(); })();`;
  const run = spawnSync(process.execPath, ["-e", script], { encoding: "utf8", timeout: 20000 });
  assert.equal(run.status, 0);
  assert.doesNotMatch(run.stderr, /server log on stderr/);
});
