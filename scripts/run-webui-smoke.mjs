// Browser smoke test of the web UI that `hackl serve` shows: a scripted
// OpenAI-compatible server answers, headless Chromium renders and clicks.
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(path.join(import.meta.dirname, "..", "packages", "vscode", "package.json"));
const { chromium } = require("playwright");

const root = path.resolve(import.meta.dirname, "..");
const work = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-webui-smoke-"));
const binary = path.join(work, process.platform === "win32" ? "hackl.exe" : "hackl");
execFileSync("go", ["build", "-o", binary, "./cmd/hackl"], { cwd: root, stdio: "inherit" });

const seen = [];
const answers = [
  "The energy is\n\n$$E = mc^2$$\n\n| symbol | meaning |\n| --- | --- |\n| $c$ | speed of light |\n\n- first\n- second",
  "4711",
];
const model = http.createServer((request, response) => {
  let body = "";
  request.on("data", (chunk) => { body += chunk; });
  request.on("end", () => {
    if (request.url.endsWith("/models")) {
      response.end(JSON.stringify({ data: [{ id: "smoke" }] }));
      return;
    }
    if (!request.url.endsWith("/chat/completions")) {
      response.writeHead(404);
      response.end();
      return;
    }
    const payload = JSON.parse(body);
    seen.push(payload.messages.at(-1));
    const content = answers.shift() ?? "done";
    response.writeHead(200, { "content-type": "text/event-stream" });
    response.end(`data: ${JSON.stringify({ choices: [{ delta: { content } }] })}\n\ndata: [DONE]\n\n`);
  });
});
await new Promise((resolve) => model.listen(0, "127.0.0.1", resolve));
const endpoint = `http://127.0.0.1:${model.address().port}/v1`;

const serve = spawn(binary, ["serve", "--endpoint", endpoint, "--port", "0", "--cwd", work], {
  env: { ...process.env, XDG_CONFIG_HOME: path.join(work, "config"), XDG_RUNTIME_DIR: path.join(work, "run") },
});
const url = await new Promise((resolve, reject) => {
  let out = "";
  serve.stdout.on("data", (chunk) => {
    out += chunk;
    const match = /Hackl WebUI: (\S+)/.exec(out);
    if (match) resolve(match[1]);
  });
  serve.on("exit", (code) => reject(new Error(`hackl serve exited with ${code}: ${out}`)));
});

const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(url);
  await page.waitForSelector("#prompt");

  // The engine panel starts closed and the toggle opens and closes it.
  assert.equal(await page.locator("#engine-panel").isVisible(), false);
  await page.click("#engine-toggle");
  assert.equal(await page.locator("#engine-panel").isVisible(), true);
  await page.click("#engine-toggle");

  // Markdown and LaTeX render.
  await page.fill("#prompt", "explain");
  await page.press("#prompt", "Enter");
  await page.waitForSelector("#thread .katex-display");
  assert.equal(await page.locator("#thread table tr").count(), 2);
  assert.equal(await page.locator("#thread .entry.assistant li").count(), 2);
  assert.ok(await page.locator("#thread .katex").count() >= 2);

  // An attached image goes with the prompt as a data URL.
  const png = path.join(work, "dot.png");
  fs.writeFileSync(png, Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "base64"));
  await page.setInputFiles("#attach-input", png);
  await page.waitForSelector("#images .image-chip");
  await page.fill("#prompt", "what number?");
  await page.press("#prompt", "Enter");
  await page.waitForFunction(() => document.querySelectorAll("#thread .entry.assistant").length === 2);
  await page.waitForFunction(() => document.getElementById("cancel").hidden);
  const last = seen.at(-1);
  assert.ok(Array.isArray(last.content) && /^data:image\/png;base64,/.test(last.content[1].image_url.url), JSON.stringify(last).slice(0, 200));
  assert.equal(await page.locator("#images").isVisible(), false);
  assert.match(await page.locator("#thread .entry.assistant").last().innerText(), /4711/);
  assert.deepEqual(errors, []);
  console.log("web UI smoke passed");
} finally {
  await browser.close();
  serve.kill();
  model.close();
  fs.rmSync(work, { recursive: true, force: true });
}
