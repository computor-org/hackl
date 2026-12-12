const assert = require("node:assert/strict");
const http = require("node:http");
const test = require("node:test");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { createServerAgent } = require("../dist/agent.js");

// The user's own config would connect their MCP servers; tests read an empty one.
const EMPTY_CONFIG = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-agent-cfg-"));

// Key-protected OpenAI-compatible endpoint as seen by `hackl serve`: /health is
// open, /models and /chat/completions answer 401 without the bearer token.
async function withAuthStub(fn) {
  const server = http.createServer((request, response) => {
    const authed = request.headers.authorization === "Bearer stub-key";
    if (request.url === "/health") {
      response.writeHead(200);
      response.end("ok");
      return;
    }
    if (request.url === "/v1/models" && authed) {
      response.setHeader("content-type", "application/json");
      response.end(JSON.stringify({ data: [{ id: "gateway-model" }] }));
      return;
    }
    if (request.url === "/v1/chat/completions" && authed) {
      response.setHeader("content-type", "application/json");
      response.end(JSON.stringify({
        choices: [{ message: { content: "stub answer" } }],
        model: "gateway-model",
      }));
      return;
    }
    response.writeHead(401);
    response.end("unauthorized");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  try {
    await fn(`http://127.0.0.1:${server.address().port}/v1`);
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
}

test("createServerAgent discovers the model through the configured API key", async () => {
  await withAuthStub(async (endpoint) => {
    const agent = await createServerAgent({
      HACKL_ENDPOINT: endpoint,
      HACKL_API_KEY: "stub-key",
      XDG_CONFIG_HOME: EMPTY_CONFIG,
    });

    assert.equal(agent.model, "gateway-model");
    assert.equal(agent.endpoint, endpoint);
  });
});

test("createServerAgent names the API key fix when the endpoint refuses the key", async () => {
  await withAuthStub(async (endpoint) => {
    await assert.rejects(
      createServerAgent({ HACKL_ENDPOINT: endpoint, XDG_CONFIG_HOME: EMPTY_CONFIG }),
      /HTTP 401: no API key or a wrong API key was sent.*HACKL_API_KEY/,
    );
  });
});

test("createServerAgent connects the MCP servers of the user config for the web UI", async () => {
  const config = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-agent-cfg-"));
  const fixture = path.join(__dirname, "..", "..", "core", "tests", "fixtures", "mcp-stdio-server.cjs");
  fs.mkdirSync(path.join(config, "hackl"));
  fs.writeFileSync(path.join(config, "hackl", "config.json"), JSON.stringify({ mcp: { fake: { type: "local", command: [process.execPath, fixture] } } }));
  await withAuthStub(async (endpoint) => {
    const agent = await createServerAgent({ HACKL_ENDPOINT: endpoint, HACKL_API_KEY: "stub-key", XDG_CONFIG_HOME: config });
    try {
      assert.deepEqual(agent.mcp.tools().map((tool) => tool.name), ["mcp__fake__first", "mcp__fake__echo"]);
    } finally {
      await agent.mcp.close();
    }
  });
});
