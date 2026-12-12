// Browser smoke test of the web UI that `hackl serve` and the desktop app
// show: a scripted backend answers, headless Chromium renders and clicks.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { createRequire } from "node:module";

const require = createRequire(import.meta.url);
const { chromium } = require("playwright");
const { createHacklServer } = require("@hackl/server");

const root = path.resolve(import.meta.dirname, "..");
const cwd = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-webui-smoke-"));
const seen = [];
const answers = [
  "The energy is\n\n$$E = mc^2$$\n\n| symbol | meaning |\n| --- | --- |\n| $c$ | speed of light |\n\n- first\n- second",
  "4711",
];
const backend = {
  async complete(messages, options) {
    seen.push(messages.at(-1));
    const content = answers.shift() ?? "done";
    options?.onDelta?.({ type: "answer", text: content });
    return { content };
  },
};

const server = await createHacklServer({
  cwd,
  backend,
  sessionConfig: { maxToolFileChars: 4000, maxContextTokens: 8192 },
  staticDir: path.join(root, "dist"),
});
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  await page.goto(`http://${server.host}:${server.port}/?token=${server.token}`);
  await page.waitForSelector("#prompt");

  // The engine panel starts closed and the toggle opens and closes it.
  assert.equal(await page.locator("#engine-panel").isVisible(), false);
  await page.click("#engine-toggle");
  assert.equal(await page.locator("#engine-panel").isVisible(), true);
  await page.click("#engine-toggle");
  assert.equal(await page.locator("#engine-panel").isVisible(), false);

  // Markdown and LaTeX render.
  await page.fill("#prompt", "explain");
  await page.press("#prompt", "Enter");
  await page.waitForSelector("#thread .katex-display");
  assert.equal(await page.locator("#thread table tr").count(), 2);
  assert.equal(await page.locator("#thread .entry.assistant li").count(), 2);
  assert.ok(await page.locator("#thread .katex").count() >= 2);

  // An attached image goes with the prompt as a data URL.
  const png = path.join(cwd, "dot.png");
  fs.writeFileSync(png, Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==", "base64"));
  await page.setInputFiles("#attach-input", png);
  await page.waitForSelector("#images .image-chip");
  await page.fill("#prompt", "what number?");
  await page.press("#prompt", "Enter");
  await page.waitForFunction(() => document.querySelectorAll("#thread .entry.assistant").length === 2);
  await page.waitForFunction(() => !document.getElementById("cancel") || document.getElementById("cancel").hidden);
  assert.match(seen.at(-1).images?.[0] ?? "", /^data:image\/png;base64,/);
  assert.equal(await page.locator("#images").isVisible(), false);
  assert.deepEqual(errors, []);
  console.log("web UI smoke passed");
} finally {
  await browser.close();
  await server.close();
  fs.rmSync(cwd, { recursive: true, force: true });
}
