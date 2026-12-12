const assert = require("node:assert/strict");
const test = require("node:test");
const {
  requestFim,
  trimAtStops,
  dedupeAgainstSuffix,
  resetFimRouteCache,
} = require("../dist/fimClient.js");

test.beforeEach(() => resetFimRouteCache());

const QWEN_SUPPORT = {
  supported: true,
  dialect: "qwen",
  stop: ["<|fim_pad|>", "<|endoftext|>", "<|im_end|>"],
  template: (prefix, suffix) => `<|fim_prefix|>${prefix}<|fim_suffix|>${suffix}<|fim_middle|>`,
};

function ok(content) {
  return { ok: true, json: async () => ({ content }) };
}

function notOk() {
  return { ok: false, json: async () => ({}) };
}

test("trimAtStops cuts at first stop", () => {
  assert.equal(trimAtStops("foo<|im_end|>bar", ["<|im_end|>"]), "foo");
  assert.equal(trimAtStops("clean", ["<|im_end|>"]), "clean");
});

test("dedupeAgainstSuffix removes trailing duplicate of suffix start", () => {
  const suffix = "}\n";
  const completion = "  console.log(x);\n" + suffix;
  assert.equal(dedupeAgainstSuffix(completion, suffix), "  console.log(x);\n");
});

test("requestFim posts /infill with input_prefix and input_suffix", async () => {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push({ url: String(url), body: JSON.parse(init.body), headers: init.headers });
    return ok("answer");
  };
  const result = await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl, model: "qwen" },
    { prefix: "before", suffix: "after", maxTokens: 32 },
  );
  assert.equal(result, "answer");
  assert.equal(calls.length, 1);
  assert.ok(calls[0].url.endsWith("/infill"));
  assert.equal(calls[0].body.input_prefix, "before");
  assert.equal(calls[0].body.input_suffix, "after");
  assert.equal(calls[0].body.model, "qwen");
  assert.equal(calls[0].body.cache_prompt, true);
  assert.equal(calls[0].headers["x-model"], undefined);
});

test("requestFim falls back to /completion when /infill fails", async () => {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push({ url: String(url), body: JSON.parse(init.body) });
    return String(url).endsWith("/infill") ? notOk() : ok("done");
  };
  const result = await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl },
    { prefix: "p", suffix: "s", maxTokens: 16 },
  );
  assert.equal(result, "done");
  assert.equal(calls.length, 2);
  assert.ok(calls[1].url.endsWith("/completion"));
  assert.equal(calls[1].body.prompt, "<|fim_prefix|>p<|fim_suffix|>s<|fim_middle|>");
});

test("requestFim returns undefined when both endpoints fail", async () => {
  const result = await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl: async () => notOk() },
    { prefix: "p", suffix: "s", maxTokens: 16 },
  );
  assert.equal(result, undefined);
});

test("requestFim returns an empty string when the endpoint answers with nothing to insert", async () => {
  // The model answered, but the stop at the first newline leaves nothing. That
  // is an empty suggestion, not an unreachable endpoint.
  const result = await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl: async () => ({ ok: true, json: async () => ({ content: "\nfoo" }) }) },
    { prefix: "p", suffix: "s", maxTokens: 16, stopAtNewline: true },
  );
  assert.equal(result, "");
});

const OPENAI_SUPPORT = {
  supported: true,
  dialect: "openai-completions",
  stop: [],
  template: (prefix) => prefix,
};

test("requestFim uses POST /v1/completions on the openai-completions dialect", async () => {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push({ url: String(url), body: JSON.parse(init.body) });
    return { ok: true, json: async () => ({ choices: [{ text: "n*n" }] }) };
  };
  const result = await requestFim(
    {
      root: "https://gateway.example",
      endpoint: "https://gateway.example/v1",
      model: "local",
      support: OPENAI_SUPPORT,
      fetchImpl,
    },
    { prefix: "def squared(n):\n    return", suffix: "\n", maxTokens: 16, stopAtNewline: true },
  );
  assert.equal(result, "n*n");
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, "https://gateway.example/v1/completions");
  assert.equal(calls[0].body.prompt, "def squared(n):\n    return");
  assert.equal(calls[0].body.suffix, "\n");
  assert.equal(calls[0].body.max_tokens, 16);
  assert.equal(calls[0].body.model, "local");
  assert.deepEqual(calls[0].body.stop, ["\n"]);
  assert.equal(calls[0].body.stream, false);
});

test("requestFim adds /v1 to the openai fallback url when the endpoint lacks it", async () => {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push(String(url));
    return { ok: true, json: async () => ({ choices: [{ text: "x" }] }) };
  };
  await requestFim(
    { root: "https://gateway.example", endpoint: "https://gateway.example/", support: OPENAI_SUPPORT, fetchImpl },
    { prefix: "p", suffix: "s", maxTokens: 8 },
  );
  assert.equal(calls.length, 1);
  assert.equal(calls[0], "https://gateway.example/v1/completions");
});

test("requestFim sends the bearer key on every route when given one, none otherwise", async () => {
  for (const support of [QWEN_SUPPORT, { ...QWEN_SUPPORT, dialect: "openai-completions", stop: [] }]) {
    for (const apiKey of ["k-123", undefined]) {
      const headers = [];
      const fetchImpl = async (_url, init) => {
        headers.push(init.headers);
        return notOk(); // forces /infill then /completion on llama routes
      };
      await requestFim(
        { root: "http://localhost:8080", support, fetchImpl, apiKey },
        { prefix: "a", suffix: "b", maxTokens: 8 },
      );
      assert.ok(headers.length >= 1);
      for (const h of headers) {
        assert.equal(h.Authorization, apiKey ? `Bearer ${apiKey}` : undefined);
      }
    }
  }
});

function openAiOk(text) {
  return { ok: true, json: async () => ({ choices: [{ text }] }) };
}

test("requestFim sends the Qwen template to /v1/completions when the llama.cpp routes are missing", async () => {
  const calls = [];
  const fetchImpl = async (url, init) => {
    calls.push({ url: String(url), body: JSON.parse(init.body) });
    return String(url).endsWith("/v1/completions") ? openAiOk("mid") : notOk();
  };
  const result = await requestFim(
    { root: "http://localhost:8000", endpoint: "http://localhost:8000/v1", support: QWEN_SUPPORT, fetchImpl, model: "qwen" },
    { prefix: "pre", suffix: "suf", maxTokens: 16 },
  );
  assert.equal(result, "mid");
  assert.deepEqual(calls.map((c) => c.url), [
    "http://localhost:8000/infill",
    "http://localhost:8000/completion",
    "http://localhost:8000/v1/completions",
  ]);
  const body = calls[2].body;
  assert.equal(body.prompt, "<|fim_prefix|>pre<|fim_suffix|>suf<|fim_middle|>");
  assert.equal(body.suffix, undefined);
  assert.equal(body.max_tokens, 16);
  assert.equal(body.model, "qwen");
  assert.ok(!body.stop.includes("\n"));
});

test("requestFim cuts a /v1/completions answer at the line break in single-line mode", async () => {
  const fetchImpl = async (url) => String(url).endsWith("/v1/completions") ? openAiOk("a + b\n    pass") : notOk();
  const result = await requestFim(
    { root: "http://localhost:8000", endpoint: "http://localhost:8000/v1", support: QWEN_SUPPORT, fetchImpl },
    { prefix: "def add(a, b):\n    return ", suffix: "\n", maxTokens: 16, stopAtNewline: true },
  );
  assert.equal(result, "a + b");
});

test("requestFim reuses the route that answered and probes again after it fails", async () => {
  const calls = [];
  let v1Up = true;
  const fetchImpl = async (url) => {
    calls.push(String(url));
    return String(url).endsWith("/v1/completions") && v1Up ? openAiOk("x") : notOk();
  };
  const options = { root: "http://localhost:1234", endpoint: "http://localhost:1234/v1", support: QWEN_SUPPORT, fetchImpl };
  const request = { prefix: "a", suffix: "b", maxTokens: 8 };
  await requestFim(options, request);
  calls.length = 0;
  assert.equal(await requestFim(options, request), "x");
  assert.deepEqual(calls, ["http://localhost:1234/v1/completions"]);
  v1Up = false;
  calls.length = 0;
  assert.equal(await requestFim(options, request), undefined);
  assert.deepEqual(calls, ["http://localhost:1234/v1/completions"]);
  calls.length = 0;
  await requestFim(options, request);
  assert.equal(calls.length, 3);
});

test("requestFim sends snippets of other files to /infill as input_extra", async () => {
  const bodies = [];
  const fetchImpl = async (_url, init) => { bodies.push(JSON.parse(init.body)); return ok("x"); };
  await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl },
    { prefix: "p", suffix: "s", maxTokens: 8, extra: [{ filename: "util.py", text: "def helper(): pass" }] },
  );
  assert.deepEqual(bodies[0].input_extra, [{ filename: "util.py", text: "def helper(): pass" }]);
});

test("requestFim streams and closes the connection once the answer is final", async () => {
  let aborted = false;
  let body;
  const events = ["first line\n", "second\n", "never read\n"].map((content) => `data: ${JSON.stringify({ content, stop: false })}\n\n`);
  const fetchImpl = async (_url, init) => {
    body = JSON.parse(init.body);
    init.signal.addEventListener("abort", () => { aborted = true; });
    const stream = new ReadableStream({ start(controller) { for (const event of events) controller.enqueue(new TextEncoder().encode(event)); } });
    return { ok: true, headers: new Headers({ "content-type": "text/event-stream" }), body: stream };
  };
  let ended;
  const result = await requestFim(
    { root: "http://localhost:8080", support: QWEN_SUPPORT, fetchImpl },
    { prefix: "p", suffix: "s", maxTokens: 64, isFinal: (text) => text.split("\n").length > 2, onEnd: (value) => { ended = value; } },
  );
  assert.equal(body.stream, true);
  assert.equal(result, "first line\nsecond\n");
  assert.equal(aborted, true);
  assert.equal(ended, false);
});
