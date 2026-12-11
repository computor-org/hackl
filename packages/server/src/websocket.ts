import * as crypto from "node:crypto";
import type { IncomingMessage } from "node:http";
import type { Duplex } from "node:stream";

// Minimal RFC 6455 server side for the loopback WebUI: text frames,
// fragmentation, ping/pong and close. Replaces the `ws` package.

const GUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11";
// Chat messages are small; a larger frame is a bug or abuse.
const MAX_MESSAGE_BYTES = 16 * 1024 * 1024;

export const OPEN = 1;
export const CLOSED = 3;

type Listener = { message: (data: string) => void; close: () => void };

export class WebSocketConnection {
  readyState = OPEN;
  private buffer = Buffer.alloc(0);
  private fragments: Buffer[] = [];
  private readonly listeners: { [K in keyof Listener]: Listener[K][] } = { message: [], close: [] };

  constructor(private readonly socket: Duplex) {
    socket.on("data", (chunk: Buffer) => this.read(chunk));
    socket.on("close", () => this.finish());
    socket.on("error", () => this.finish());
  }

  on<K extends keyof Listener>(event: K, listener: Listener[K]): void {
    this.listeners[event].push(listener);
  }

  send(text: string): void {
    if (this.readyState === OPEN) this.socket.write(frame(0x1, Buffer.from(text, "utf8")));
  }

  close(code = 1000): void {
    if (this.readyState !== OPEN) return;
    const body = Buffer.alloc(2);
    body.writeUInt16BE(code);
    this.socket.end(frame(0x8, body));
    this.finish();
  }

  terminate(): void {
    this.socket.destroy();
    this.finish();
  }

  private finish(): void {
    if (this.readyState === CLOSED) return;
    this.readyState = CLOSED;
    for (const listener of this.listeners.close) listener();
  }

  private read(chunk: Buffer): void {
    this.buffer = Buffer.concat([this.buffer, chunk]);
    for (;;) {
      const parsed = parseFrame(this.buffer);
      if (parsed === "incomplete") return;
      if (parsed === "invalid") return this.close(1002);
      this.buffer = this.buffer.subarray(parsed.length);
      this.handle(parsed.fin, parsed.opcode, parsed.payload);
      if (this.readyState !== OPEN) return;
    }
  }

  private handle(fin: boolean, opcode: number, payload: Buffer): void {
    if (opcode === 0x8) return this.close();
    if (opcode === 0x9) return void this.socket.write(frame(0xa, payload));
    if (opcode === 0xa) return;
    if (opcode !== 0x0 && opcode !== 0x1 && opcode !== 0x2) return this.close(1002);
    this.fragments.push(payload);
    if (this.fragments.reduce((n, b) => n + b.length, 0) > MAX_MESSAGE_BYTES) return this.close(1009);
    if (!fin) return;
    const text = Buffer.concat(this.fragments).toString("utf8");
    this.fragments = [];
    for (const listener of this.listeners.message) listener(text);
  }
}

// Completes the handshake on an HTTP upgrade request, or answers 400.
export function acceptUpgrade(req: IncomingMessage, socket: Duplex, head: Buffer): WebSocketConnection | undefined {
  const key = req.headers["sec-websocket-key"];
  if (req.headers.upgrade?.toLowerCase() !== "websocket" || typeof key !== "string") {
    socket.end("HTTP/1.1 400 Bad Request\r\n\r\n");
    return undefined;
  }
  const accept = crypto.createHash("sha1").update(key + GUID).digest("base64");
  socket.write(
    "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
    + `Sec-WebSocket-Accept: ${accept}\r\n\r\n`,
  );
  const connection = new WebSocketConnection(socket);
  if (head.length) socket.unshift(head);
  return connection;
}

export function frame(opcode: number, payload: Buffer): Buffer {
  const length = payload.length;
  const header = length < 126 ? Buffer.alloc(2) : length < 65536 ? Buffer.alloc(4) : Buffer.alloc(10);
  header[0] = 0x80 | opcode;
  if (length < 126) {
    header[1] = length;
  } else if (length < 65536) {
    header[1] = 126;
    header.writeUInt16BE(length, 2);
  } else {
    header[1] = 127;
    header.writeBigUInt64BE(BigInt(length), 2);
  }
  return Buffer.concat([header, payload]);
}

type Parsed = { fin: boolean; opcode: number; payload: Buffer; length: number };

// Client frames must be masked (RFC 6455 5.1).
export function parseFrame(data: Buffer): Parsed | "incomplete" | "invalid" {
  if (data.length < 2) return "incomplete";
  const fin = (data[0] & 0x80) !== 0;
  const opcode = data[0] & 0x0f;
  if ((data[1] & 0x80) === 0) return "invalid";
  let length = data[1] & 0x7f;
  let offset = 2;
  if (length === 126) {
    if (data.length < 4) return "incomplete";
    length = data.readUInt16BE(2);
    offset = 4;
  } else if (length === 127) {
    if (data.length < 10) return "incomplete";
    const big = data.readBigUInt64BE(2);
    if (big > BigInt(MAX_MESSAGE_BYTES)) return "invalid";
    length = Number(big);
    offset = 10;
  }
  if (data.length < offset + 4 + length) return "incomplete";
  const mask = data.subarray(offset, offset + 4);
  const payload = Buffer.alloc(length);
  for (let i = 0; i < length; i++) payload[i] = data[offset + 4 + i] ^ mask[i % 4];
  return { fin, opcode, payload, length: offset + 4 + length };
}
