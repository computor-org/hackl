import { spawn, type ChildProcess } from "node:child_process";

// Minimal Model Context Protocol client: JSON-RPC 2.0 over stdio (newline-
// delimited) or Streamable HTTP. Hackl only lists and calls tools, so this
// replaces the official SDK and its ~100 transitive packages.

export const MCP_PROTOCOL_VERSION = "2025-06-18";
const REQUEST_TIMEOUT_MS = 60000;

interface JsonRpcMessage {
  jsonrpc: "2.0";
  id?: number | string;
  method?: string;
  params?: unknown;
  result?: unknown;
  error?: { code: number; message: string };
}

export interface McpTransport {
  // Sends one message. Replies may arrive through onMessage at any time.
  send(message: JsonRpcMessage): Promise<void>;
  onMessage(handler: (message: JsonRpcMessage) => void): void;
  close(): Promise<void>;
}

export interface McpTool {
  name: string;
  description?: string;
  inputSchema?: unknown;
}

export class McpClient {
  private nextId = 1;
  private readonly pending = new Map<number, { resolve: (v: unknown) => void; reject: (e: Error) => void; timer: NodeJS.Timeout }>();

  constructor(private readonly transport: McpTransport, private readonly timeoutMs = REQUEST_TIMEOUT_MS) {
    transport.onMessage((message) => this.dispatch(message));
  }

  async connect(clientInfo: { name: string; version: string }): Promise<void> {
    await this.request("initialize", { protocolVersion: MCP_PROTOCOL_VERSION, capabilities: {}, clientInfo });
    await this.transport.send({ jsonrpc: "2.0", method: "notifications/initialized" });
  }

  async listTools(): Promise<{ tools: McpTool[] }> {
    const tools: McpTool[] = [];
    let cursor: string | undefined;
    do {
      const page = await this.request("tools/list", cursor ? { cursor } : {}) as { tools?: McpTool[]; nextCursor?: string };
      tools.push(...(page?.tools ?? []));
      cursor = page?.nextCursor;
    } while (cursor);
    return { tools };
  }

  callTool(params: { name: string; arguments: Record<string, unknown> }): Promise<any> {
    return this.request("tools/call", params);
  }

  async close(): Promise<void> {
    for (const [, waiter] of this.pending) {
      clearTimeout(waiter.timer);
      waiter.reject(new Error("MCP connection closed"));
    }
    this.pending.clear();
    await this.transport.close();
  }

  private request(method: string, params: unknown): Promise<unknown> {
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`MCP request ${method} timed out after ${this.timeoutMs / 1000} s`));
      }, this.timeoutMs);
      this.pending.set(id, { resolve, reject, timer });
      this.transport.send({ jsonrpc: "2.0", id, method, params }).catch((error) => {
        clearTimeout(timer);
        this.pending.delete(id);
        reject(error instanceof Error ? error : new Error(String(error)));
      });
    });
  }

  private dispatch(message: JsonRpcMessage): void {
    if (message.method !== undefined) {
      // Server-to-client request: answer ping, refuse everything else.
      if (message.id === undefined) return;
      const reply: JsonRpcMessage = message.method === "ping"
        ? { jsonrpc: "2.0", id: message.id, result: {} }
        : { jsonrpc: "2.0", id: message.id, error: { code: -32601, message: `Method not found: ${message.method}` } };
      this.transport.send(reply).catch(() => {});
      return;
    }
    const waiter = typeof message.id === "number" ? this.pending.get(message.id) : undefined;
    if (!waiter) return;
    this.pending.delete(message.id as number);
    clearTimeout(waiter.timer);
    if (message.error) waiter.reject(new Error(`MCP error ${message.error.code}: ${message.error.message}`));
    else waiter.resolve(message.result);
  }
}

export class StdioTransport implements McpTransport {
  private readonly child: ChildProcess;
  private handler: (message: JsonRpcMessage) => void = () => {};
  private buffer = "";
  private exitError: Error | undefined;
  // Server logs would interleave with the chat in a terminal; only their end
  // is kept, to explain a server that exits.
  private stderrTail = "";

  constructor(command: string, args: string[], env: Record<string, string>) {
    this.child = spawn(command, args, { env, stdio: ["pipe", "pipe", "pipe"], windowsHide: true });
    this.child.stderr!.setEncoding("utf8");
    this.child.stderr!.on("data", (chunk: string) => { this.stderrTail = (this.stderrTail + chunk).slice(-1000); });
    this.child.on("error", (error) => { this.exitError = error; });
    this.child.on("exit", (code) => {
      const last = this.stderrTail.trim().split("\n").at(-1);
      this.exitError ??= new Error(`MCP server exited with code ${code}${last ? `: ${last}` : ""}`);
    });
    this.child.stdout!.setEncoding("utf8");
    this.child.stdout!.on("data", (chunk: string) => this.read(chunk));
  }

  onMessage(handler: (message: JsonRpcMessage) => void): void {
    this.handler = handler;
  }

  send(message: JsonRpcMessage): Promise<void> {
    if (this.exitError) return Promise.reject(this.exitError);
    return new Promise((resolve, reject) => {
      this.child.stdin!.write(`${JSON.stringify(message)}\n`, (error) => (error ? reject(error) : resolve()));
    });
  }

  async close(): Promise<void> {
    this.child.stdin?.end();
    if (this.child.exitCode === null) this.child.kill();
  }

  private read(chunk: string): void {
    this.buffer += chunk;
    let newline: number;
    while ((newline = this.buffer.indexOf("\n")) >= 0) {
      const line = this.buffer.slice(0, newline).trim();
      this.buffer = this.buffer.slice(newline + 1);
      if (!line) continue;
      try { this.handler(JSON.parse(line)); } catch { /* a server log line on stdout */ }
    }
  }
}

export class StreamableHttpTransport implements McpTransport {
  private handler: (message: JsonRpcMessage) => void = () => {};
  private sessionId: string | undefined;
  private initialized = false;

  constructor(private readonly url: string, private readonly headers: Record<string, string> = {}) {}

  onMessage(handler: (message: JsonRpcMessage) => void): void {
    this.handler = handler;
  }

  async send(message: JsonRpcMessage): Promise<void> {
    const response = await fetch(this.url, {
      method: "POST",
      headers: {
        ...this.headers,
        "Content-Type": "application/json",
        Accept: "application/json, text/event-stream",
        ...(this.sessionId ? { "Mcp-Session-Id": this.sessionId } : {}),
        ...(this.initialized ? { "MCP-Protocol-Version": MCP_PROTOCOL_VERSION } : {}),
      },
      body: JSON.stringify(message),
    });
    if (!response.ok && response.status !== 202) {
      throw new Error(`MCP HTTP ${response.status} from ${this.url}`);
    }
    this.sessionId = response.headers.get("mcp-session-id") ?? this.sessionId;
    if (message.method === "notifications/initialized") this.initialized = true;
    const type = response.headers.get("content-type") ?? "";
    if (type.includes("text/event-stream")) {
      this.readEvents(await response.text());
    } else if (type.includes("application/json")) {
      const body = await response.json() as JsonRpcMessage | JsonRpcMessage[];
      for (const item of Array.isArray(body) ? body : [body]) this.handler(item);
    }
  }

  async close(): Promise<void> {
    if (!this.sessionId) return;
    await fetch(this.url, { method: "DELETE", headers: { ...this.headers, "Mcp-Session-Id": this.sessionId } }).catch(() => {});
  }

  // A POST answered as an event stream ends once its response is sent.
  private readEvents(text: string): void {
    for (const event of text.split(/\r?\n\r?\n/)) {
      const data = event.split(/\r?\n/).filter((l) => l.startsWith("data:")).map((l) => l.slice(5).trimStart()).join("\n");
      if (!data) continue;
      try { this.handler(JSON.parse(data)); } catch { /* not JSON-RPC */ }
    }
  }
}
