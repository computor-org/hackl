const assert = require("node:assert/strict");
const test = require("node:test");
const { frame, parseFrame } = require("../dist/websocket.js");

function masked(opcode, payload, fin = true) {
  const mask = Buffer.from([1, 2, 3, 4]);
  const plain = frame(opcode, payload);
  const headerLength = plain.length - payload.length;
  const header = Buffer.from(plain.subarray(0, headerLength));
  header[0] = (fin ? 0x80 : 0) | opcode;
  header[1] |= 0x80;
  const body = Buffer.from(payload.map((b, i) => b ^ mask[i % 4]));
  return Buffer.concat([header, mask, body]);
}

test("parseFrame reads masked frames of every length encoding", () => {
  for (const size of [5, 300, 70000]) {
    const payload = Buffer.alloc(size, 0x61);
    const parsed = parseFrame(masked(0x1, payload));
    assert.equal(parsed.payload.length, size);
    assert.ok(parsed.payload.equals(payload));
  }
});

test("parseFrame waits for incomplete data and rejects unmasked client frames", () => {
  const full = masked(0x1, Buffer.from("hello"));
  assert.equal(parseFrame(full.subarray(0, full.length - 1)), "incomplete");
  assert.equal(parseFrame(frame(0x1, Buffer.from("hi"))), "invalid");
});

test("parseFrame keeps the fin bit for fragmented messages", () => {
  assert.equal(parseFrame(masked(0x1, Buffer.from("a"), false)).fin, false);
  assert.equal(parseFrame(masked(0x0, Buffer.from("b"))).fin, true);
});
