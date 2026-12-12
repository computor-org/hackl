import type { ChildProcessWithoutNullStreams } from "node:child_process";

// JSON-RPC 2.0 over a child process's stdio: newline-delimited for the Agent
// Client Protocol, Content-Length framed for LSP.

export type Framing = "lines" | "headers";
type Handler = (params: any) => unknown | Promise<unknown>;

export class RpcError extends Error {
  constructor(readonly code: number, message: string) {
    super(message);
  }
}

export class Rpc {
  private nextId = 1;
  private buffer = Buffer.alloc(0);
  private readonly pending = new Map<number, { resolve: (v: any) => void; reject: (e: Error) => void }>();
  private readonly requests = new Map<string, Handler>();
  private readonly notifications = new Map<string, Handler>();
  private closed: Error | undefined;

  constructor(private readonly child: ChildProcessWithoutNullStreams, private readonly framing: Framing) {
    child.stdout.on("data", (chunk: Buffer) => this.read(chunk));
    child.on("exit", (code) => this.close(new Error(`hackl exited with code ${code}`)));
    child.on("error", (error) => this.close(error));
  }

  onRequest(method: string, handler: Handler): void {
    this.requests.set(method, handler);
  }

  onNotification(method: string, handler: Handler): void {
    this.notifications.set(method, handler);
  }

  request<T = any>(method: string, params: unknown, signal?: AbortSignal): Promise<T> {
    if (this.closed) return Promise.reject(this.closed);
    const id = this.nextId++;
    return new Promise<T>((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      // LSP and ACP name the cancel notification differently.
      const abort = (): void => {
        if (this.framing === "headers") this.notify("$/cancelRequest", { id });
        else this.notify("$/cancel_request", { requestId: id });
      };
      signal?.addEventListener("abort", abort, { once: true });
      const done = (): void => signal?.removeEventListener("abort", abort);
      this.pending.set(id, {
        resolve: (value) => { done(); resolve(value); },
        reject: (error) => { done(); reject(error); },
      });
      this.write({ jsonrpc: "2.0", id, method, params });
    });
  }

  notify(method: string, params: unknown): void {
    if (!this.closed) this.write({ jsonrpc: "2.0", method, params });
  }

  dispose(): void {
    this.close(new Error("hackl stopped"));
    this.child.stdin.end();
    if (this.child.exitCode === null) setTimeout(() => this.child.kill(), 2000).unref();
  }

  private close(error: Error): void {
    if (this.closed) return;
    this.closed = error;
    for (const waiter of this.pending.values()) waiter.reject(error);
    this.pending.clear();
  }

  private write(message: unknown): void {
    const body = Buffer.from(JSON.stringify(message), "utf8");
    if (this.framing === "headers") {
      this.child.stdin.write(`Content-Length: ${body.length}\r\n\r\n`);
      this.child.stdin.write(body);
    } else {
      this.child.stdin.write(Buffer.concat([body, Buffer.from("\n")]));
    }
  }

  private read(chunk: Buffer): void {
    this.buffer = Buffer.concat([this.buffer, chunk]);
    for (;;) {
      let body: Buffer;
      if (this.framing === "headers") {
        const end = this.buffer.indexOf("\r\n\r\n");
        if (end < 0) return;
        const match = /Content-Length:\s*(\d+)/i.exec(this.buffer.subarray(0, end).toString("ascii"));
        const length = match ? Number(match[1]) : 0;
        if (this.buffer.length < end + 4 + length) return;
        body = this.buffer.subarray(end + 4, end + 4 + length);
        this.buffer = this.buffer.subarray(end + 4 + length);
      } else {
        const newline = this.buffer.indexOf(10);
        if (newline < 0) return;
        body = this.buffer.subarray(0, newline);
        this.buffer = this.buffer.subarray(newline + 1);
      }
      let message: any;
      try {
        message = JSON.parse(body.toString("utf8"));
      } catch {
        continue;
      }
      void this.dispatch(message);
    }
  }

  private async dispatch(message: any): Promise<void> {
    if (message.method === undefined) {
      const waiter = this.pending.get(message.id);
      if (!waiter) return;
      this.pending.delete(message.id);
      if (message.error) waiter.reject(new RpcError(message.error.code, message.error.message));
      else waiter.resolve(message.result);
      return;
    }
    if (message.id === undefined) {
      this.notifications.get(message.method)?.(message.params);
      return;
    }
    const handler = this.requests.get(message.method);
    if (!handler) {
      this.write({ jsonrpc: "2.0", id: message.id, error: { code: -32601, message: `Method not found: ${message.method}` } });
      return;
    }
    try {
      this.write({ jsonrpc: "2.0", id: message.id, result: (await handler(message.params)) ?? null });
    } catch (error) {
      this.write({ jsonrpc: "2.0", id: message.id, error: { code: -32603, message: error instanceof Error ? error.message : String(error) } });
    }
  }
}
