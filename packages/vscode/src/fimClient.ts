import { FimSupport } from "./fimDetect";

export interface FimRequest {
  prefix: string;
  suffix: string;
  maxTokens: number;
  // Stop the server at the first line break. Off for blocks and after a block
  // opener, where the answer starts on the next line.
  stopAtNewline?: boolean;
  // Snippets of other files; only llama.cpp's /infill takes them.
  extra?: { filename: string; text: string }[];
  // Streams the answer and stops the server as soon as this returns true.
  isFinal?: (text: string) => boolean;
  // Whether the model ended the answer itself rather than at a limit.
  onEnd?: (ended: boolean) => void;
  signal?: AbortSignal;
}

export interface FimClientOptions {
  root: string;
  // Full endpoint including /v1; needed by the OpenAI /v1/completions fallback.
  endpoint?: string;
  model?: string;
  // Bearer token; only set when the endpoint is the one the key belongs to.
  apiKey?: string;
  support: FimSupport;
  fetchImpl?: typeof fetch;
  maxPredictMs?: number;
}

const DEFAULT_MAX_PREDICT_MS = 1000;

export function trimAtStops(text: string, stops: string[]): string {
  let cut = text.length;
  for (const stop of stops) {
    if (!stop) continue;
    const index = text.indexOf(stop);
    if (index >= 0 && index < cut) {
      cut = index;
    }
  }
  return text.slice(0, cut);
}

export function dedupeAgainstSuffix(completion: string, suffix: string): string {
  if (!completion || !suffix) return completion;
  const leading = suffix.slice(0, 32);
  if (leading && completion.endsWith(leading)) {
    return completion.slice(0, completion.length - leading.length);
  }
  return completion;
}

// undefined: no route answered. "": the endpoint answered with nothing to insert.
export async function requestFim(options: FimClientOptions, request: FimRequest): Promise<string | undefined> {
  const fetchImpl = options.fetchImpl ?? fetch;
  const root = options.root.replace(/\/+$/, "");
  const { prefix, suffix } = request;
  const stops = request.stopAtNewline ? [...options.support.stop, "\n"] : [...options.support.stop, "\n\n\n"];

  if (options.support.dialect === "openai-completions") {
    const text = await tryPost(
      fetchImpl,
      openAiCompletionsUrl(options.endpoint ?? root),
      {
        prompt: prefix,
        suffix,
        max_tokens: request.maxTokens,
        temperature: 0.15,
        stop: stops,
        ...(options.model ? { model: options.model } : {}),
      },
      request,
      options.apiKey,
      "openai",
    );
    return text === undefined ? undefined : finalise(text, suffix, stops);
  }

  const sharedBody = {
    n_predict: request.maxTokens,
    temperature: 0.15,
    top_p: 0.9,
    top_k: 40,
    cache_prompt: true,
    stop: stops,
    t_max_predict_ms: options.maxPredictMs ?? DEFAULT_MAX_PREDICT_MS,
    ...(options.model ? { model: options.model } : {}),
  };
  const routes: Record<FimRoute, () => Promise<string | undefined>> = {
    infill: () => tryPost(fetchImpl, `${root}/infill`,
      { ...sharedBody, input_prefix: prefix, input_suffix: suffix, prompt: "", ...(request.extra?.length ? { input_extra: request.extra } : {}) }, request, options.apiKey),
    completion: () => tryPost(fetchImpl, `${root}/completion`,
      { ...sharedBody, prompt: options.support.template(prefix, suffix) }, request, options.apiKey),
    // LM Studio, oMLX and other OpenAI-style servers have no llama.cpp routes but
    // pass the FIM markers through as special tokens in a raw text completion.
    "v1-completions": () => tryPost(fetchImpl, openAiCompletionsUrl(options.endpoint ?? root), {
      prompt: options.support.template(prefix, suffix),
      max_tokens: request.maxTokens,
      temperature: 0.15,
      // oMLX before 0.8.5 ended generation at once on a bare newline stop;
      // finalise() cuts lines here instead.
      stop: options.support.stop,
      ...(options.model ? { model: options.model } : {}),
    }, request, options.apiKey, "openai"),
  };
  const known = workingRoute.get(root);
  for (const route of known ? [known] : FIM_ROUTES) {
    const text = await routes[route]();
    if (text !== undefined) {
      workingRoute.set(root, route);
      return finalise(text, suffix, stops);
    }
  }
  // A remembered route that stopped answering (server swapped) is probed afresh next time.
  workingRoute.delete(root);
  return undefined;
}

type FimRoute = "infill" | "completion" | "v1-completions";
const FIM_ROUTES: FimRoute[] = ["infill", "completion", "v1-completions"];
// Per server root, so each keystroke costs one request once the route is known.
const workingRoute = new Map<string, FimRoute>();

export function resetFimRouteCache(): void {
  workingRoute.clear();
}

async function tryPost(
  fetchImpl: typeof fetch,
  url: string,
  body: Record<string, unknown>,
  request: FimRequest,
  apiKey: string | undefined,
  shape: "llama" | "openai" = "llama",
): Promise<string | undefined> {
  // A local controller, so stopping a finished stream does not abort the caller.
  const controller = new AbortController();
  const abort = () => controller.abort();
  request.signal?.addEventListener("abort", abort, { once: true });
  try {
    const response = await fetchImpl(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        ...(apiKey ? { Authorization: `Bearer ${apiKey}` } : {}),
      },
      body: JSON.stringify({ ...body, stream: Boolean(request.isFinal) }),
      signal: controller.signal,
    });
    if (!response.ok) return undefined;
    const streamed = response.headers?.get?.("content-type")?.includes("text/event-stream") && response.body;
    const answer = streamed ? await readStream(response.body!, request, shape, controller) : piece(await response.json(), shape);
    if (answer.text === undefined) return undefined;
    request.onEnd?.(answer.ended);
    return answer.text;
  } catch {
    return undefined;
  } finally {
    request.signal?.removeEventListener("abort", abort);
  }
}

interface Piece {
  text?: string;
  ended: boolean;
  last?: boolean;
}

function piece(data: unknown, shape: "llama" | "openai"): Piece {
  const record = (data ?? {}) as { content?: unknown; stop?: unknown; stop_type?: unknown; choices?: unknown };
  if (shape === "openai") {
    const first = Array.isArray(record.choices) ? record.choices[0] as { text?: unknown; finish_reason?: unknown } : undefined;
    return { text: typeof first?.text === "string" ? first.text : undefined, ended: first?.finish_reason === "stop", last: first?.finish_reason != null };
  }
  const ended = record.stop_type === "eos" || record.stop_type === "word";
  return { text: typeof record.content === "string" ? record.content : undefined, ended, last: record.stop === true };
}

// Server-sent events from llama.cpp or an OpenAI-style server. Closing the
// connection early also stops llama.cpp generating, which frees its slot.
async function readStream(
  body: ReadableStream<Uint8Array>,
  request: FimRequest,
  shape: "llama" | "openai",
  controller: AbortController,
): Promise<Piece> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let pending = "";
  let text = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return { text, ended: false };
    pending += decoder.decode(value, { stream: true });
    const lines = pending.split("\n");
    pending = lines.pop() ?? "";
    for (const line of lines) {
      const data = line.startsWith("data:") ? line.slice(5).trim() : "";
      if (!data) continue;
      if (data === "[DONE]") return { text, ended: false };
      const next = piece(JSON.parse(data), shape);
      text += next.text ?? "";
      if (next.last) return { text, ended: next.ended };
      if (request.isFinal?.(text)) {
        controller.abort();
        return { text, ended: false };
      }
    }
  }
}

function openAiCompletionsUrl(endpoint: string): string {
  const base = endpoint.replace(/\/+$/, "");
  return `${base.endsWith("/v1") ? base : `${base}/v1`}/completions`;
}

function finalise(content: string, suffix: string, stops: string[]): string {
  return dedupeAgainstSuffix(trimAtStops(content, stops), suffix);
}
