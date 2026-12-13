const assert = require("node:assert/strict");
const test = require("node:test");
const { ChatSession } = require("../dist/chatSession");

test("ChatSession sends prompts without history, which the binary keeps", async () => {
  const calls = [];
  const posted = [];
  const session = new ChatSession(async (args) => {
    calls.push(args);
    return "answer";
  });

  await session.handle({ type: "prompt", prompt: " first ", mode: "work" }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.equal(calls[0].prompt, "first");
  assert.equal(calls[0].mode, "work");
  assert.equal("history" in calls[0], false);
  assert.deepEqual(posted.map((message) => message.type), ["status", "answer"]);
});

test("ChatSession accepts empty prompts when annotations are requested", async () => {
  const calls = [];
  const posted = [];
  const session = new ChatSession(async ({ prompt, options }) => {
    calls.push({ prompt, createAnnotations: options.createAnnotations });
    return "answer";
  });

  await session.handle({ type: "prompt", prompt: "   ", createAnnotations: true }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.deepEqual(calls, [{ prompt: "", createAnnotations: true }]);
  assert.deepEqual(posted.map((message) => message.type), ["status", "answer"]);
});

test("ChatSession accepts empty prompts when annotation context is attached", async () => {
  const calls = [];
  const posted = [];
  const target = { id: "ann", kind: "source-range", metadata: { note: "please clarify" } };
  const basket = {
    snapshot: () => ({ targets: [target] }),
    onDidChange: () => ({ dispose() {} }),
    remove: () => undefined,
    clear: () => undefined,
  };
  const session = new ChatSession(async ({ prompt, targets, options }) => {
    calls.push({ prompt, targets, createAnnotations: options.createAnnotations });
    return "answer";
  }, basket);

  await session.handle({ type: "prompt", prompt: "   " }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.deepEqual(calls, [{ prompt: "", targets: [target], createAnnotations: false }]);
  assert.deepEqual(posted.map((message) => message.type), ["status", "answer"]);
});

test("ChatSession treats non-exact review text as normal chat", async () => {
  const calls = [];
  const session = new ChatSession(async ({ prompt, mode, options }) => {
    calls.push({ prompt, mode, createAnnotations: options.createAnnotations });
    return "answer";
  });

  await session.handle({ type: "prompt", prompt: "/review file", mode: "work" }, () => Promise.resolve(true));
  await session.handle({ type: "prompt", prompt: "review this", mode: "edit" }, () => Promise.resolve(true));

  assert.deepEqual(calls, [
    { prompt: "/review file", mode: "work", createAnnotations: false },
    { prompt: "review this", mode: "edit", createAnnotations: false },
  ]);
});

test("ChatSession /review forces Ask mode and annotations", async () => {
  const calls = [];
  const target = {
    id: "src",
    kind: "source-range",
    relativePath: "src/a.ts",
    startLine: 2,
    endLine: 8,
  };
  const posted = [];
  const session = new ChatSession(
    async ({ prompt, mode, options, targets }) => {
      calls.push({ prompt, mode, createAnnotations: options.createAnnotations, targets });
      return "answer";
    },
    undefined,
    async () => [target],
  );

  await session.handle({ type: "prompt", prompt: "/review", mode: "agent", createAnnotations: false }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.deepEqual(calls, [{
    prompt: "/review",
    mode: "ask",
    createAnnotations: true,
    targets: [target],
  }]);
  assert.deepEqual(posted.map((message) => message.type), ["status", "status", "answer"]);
  assert.match(posted[1].text, /Reviewing:\n- src/);
});

test("ChatSession /review reports missing review targets", async () => {
  const posted = [];
  const session = new ChatSession(
    async () => "answer",
    undefined,
    async () => ({ error: "Stage changes, attach context, or open a file first." }),
  );

  await session.handle({ type: "prompt", prompt: "/review", mode: "work" }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.deepEqual(posted, [
    { type: "status", text: "Preprocessing..." },
    { type: "error", text: "Stage changes, attach context, or open a file first." },
  ]);
});

test("ChatSession shows and clears the binary's conversation", async () => {
  const posted = [];
  const cleared = [];
  let entries = [{ role: "user", content: "question" }, { role: "assistant", content: "answer" }];
  const conversation = {
    history: async (root) => (root === "/w" ? entries : []),
    clear: async (root) => { cleared.push(root); entries = []; },
    undo: async () => ({ ok: true, message: "" }),
  };
  const session = new ChatSession(async () => "answer", undefined, undefined, () => "/w", conversation);
  const post = (message) => {
    posted.push(message);
    return Promise.resolve(true);
  };

  await session.handle({ type: "ready" }, post);
  await session.handle({ type: "clear" }, post);
  await session.handle({ type: "ready" }, post);

  assert.deepEqual(posted, [
    { type: "history", entries: [{ role: "user", content: "question" }, { role: "assistant", content: "answer" }] },
    { type: "cleared" },
    { type: "history", entries: [] },
  ]);
  assert.deepEqual(cleared, ["/w"]);
});

test("ChatSession reports errors without keeping failed user prompts", async () => {
  const posted = [];
  const session = new ChatSession(async () => {
    throw new Error("backend failed");
  });
  const post = (message) => {
    posted.push(message);
    return Promise.resolve(true);
  };

  await session.handle({ type: "prompt", prompt: "question" }, post);
  await session.handle({ type: "ready" }, post);

  assert.deepEqual(posted, [
    { type: "status", text: "Preprocessing..." },
    { type: "error", text: "backend failed" },
    { type: "history", entries: [] },
  ]);
});

test("ChatSession forwards progress, metrics, and reasoning", async () => {
  const posted = [];
  const session = new ChatSession(async ({ progress }) => {
    progress({ type: "phase", text: "Preprocessing 9 ms", inputTokens: 100, maxContextTokens: 1000 });
    progress({ type: "delta", channel: "reasoning", text: "checking" });
    return { content: "answer", reasoning: "checking" };
  });

  await session.handle({ type: "prompt", prompt: "question" }, (message) => {
    posted.push(message);
    return Promise.resolve(true);
  });

  assert.deepEqual(posted, [
    { type: "status", text: "Preprocessing..." },
    { type: "status", text: "Preprocessing 9 ms" },
    { type: "metrics", inputTokens: 100, maxContextTokens: 1000 },
    { type: "assistantDelta", channel: "reasoning", text: "checking" },
    { type: "answer", text: "answer", reasoning: "checking" },
  ]);
});

test("ChatSession resolves inline approval responses", async () => {
  const posted = [];
  const session = new ChatSession(async ({ requestApproval }) => {
    const approved = await requestApproval({ title: "Run command?", detail: "npm test", approveLabel: "Run", denyLabel: "Deny" });
    return approved ? "approved" : "denied";
  });
  const post = (message) => { posted.push(message); return Promise.resolve(true); };
  const pending = session.handle({ type: "prompt", prompt: "test" }, post);
  await new Promise((resolve) => setImmediate(resolve));
  const approval = posted.find((message) => message.type === "approvalRequested");
  assert.ok(approval);
  await session.handle({ type: "approvalResponse", approvalId: approval.id, approved: true }, post);
  await pending;
  assert.deepEqual(posted.map((message) => message.type), ["status", "approvalRequested", "answer"]);
  assert.equal(posted.at(-1).text, "approved");
});

test("only image data URLs from the webview reach the model, at most four", () => {
  const { promptImages } = require("../dist/chatSession.js");
  const png = "data:image/png;base64,AAAA";
  assert.deepEqual(promptImages([png, "javascript:alert(1)", 7, "data:text/html;base64,PGI+"]), [png]);
  assert.equal(promptImages([png, png, png, png, png]).length, 4);
  assert.equal(promptImages("nope"), undefined);
  assert.equal(promptImages([]), undefined);
});
