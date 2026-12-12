const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const { spawnSync } = require("node:child_process");
const { readMediaFile, detectVision } = require("../dist/media.js");
const { wireMessage } = require("../dist/chatClient.js");
const { buildToolResultMessage } = require("../dist/tools.js");
const { completeWithTools } = require("../dist/toolLoop.js");

const PNG = Buffer.from("89504e470d0a1a0a0000000d4948445200000001000000010806000000", "hex");

test("an image is read as a data URL and reaches the model with the tool result", async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-media-"));
  try {
    fs.writeFileSync(path.join(dir, "shot.png"), PNG);
    const result = await readMediaFile(path.join(dir, "shot.png"), "shot.png", {}, 1000);
    assert.equal(result.content, "Image shot.png is attached to this message.");
    assert.equal(result.images[0], `data:image/png;base64,${PNG.toString("base64")}`);
    assert.equal(await readMediaFile(path.join(dir, "a.txt"), "a.txt", {}, 1000), undefined);

    const sent = [];
    const replies = ['HACKL_TOOL {"name":"read_file","path":"shot.png"}', "A red dot."];
    await completeWithTools({
      backend: { async complete(messages) { sent.push(messages.map(wireMessage)); return { content: replies.shift() }; } },
      messages: [{ role: "user", content: "what is in shot.png?" }],
      maxToolCalls: 4,
      runTool: async () => result,
    });
    const last = sent[1].at(-1);
    assert.deepEqual(last.content[1], { type: "image_url", image_url: { url: result.images[0] } });
    assert.match(last.content[0].text, /^HACKL_TOOL_RESULT read_file ok/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

const hasPdftotext = spawnSync("pdftotext", ["-v"]).error === undefined;
test("a PDF is read as text, page range by start_line and end_line", { skip: !hasPdftotext }, async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "hackl-media-"));
  try {
    const pdf = "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj 3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 100]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj 4 0 obj<</Length 41>>stream\nBT /F1 12 Tf 20 50 Td (beta 0.031) Tj ET\nendstream endobj 5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n";
    fs.writeFileSync(path.join(dir, "r.pdf"), pdf);
    const result = await readMediaFile(path.join(dir, "r.pdf"), "r.pdf", {}, 1000);
    assert.equal(result.ok, true);
    assert.match(result.content, /^PDF r\.pdf, pages 1-20[\s\S]*beta 0\.031/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("vision support is read from llama.cpp's /props or the model's capabilities", async () => {
  const respond = (routes) => async (url) => {
    const body = routes[new URL(url).pathname];
    return body ? { ok: true, json: async () => body } : { ok: false, json: async () => ({}) };
  };
  assert.equal(await detectVision("http://h:8080/v1", "qwen", respond({ "/props": { modalities: { vision: true } } })), true);
  assert.equal(await detectVision("http://h:8080/v1", "qwen", respond({ "/props": { modalities: { vision: false } } })), false);
  assert.equal(await detectVision("http://h:1234/v1", "m", respond({ "/v1/models": { data: [{ id: "m", capabilities: ["completion", "multimodal"] }] } })), true);
  assert.equal(await detectVision("http://h:1234/v1", "m", respond({})), undefined);
});

test("a message without images keeps plain text content", () => {
  assert.deepEqual(wireMessage({ role: "user", content: "hi" }), { role: "user", content: "hi" });
  assert.match(buildToolResultMessage({ name: "read_file", path: "x.png" }, { ok: true, content: "c" }), /path: x\.png/);
});
