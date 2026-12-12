import { FimSupport } from "./fimDetect";

export interface FimRequest {
  prefix: string;
  suffix: string;
  maxTokens: number;
  multiLine?: boolean;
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

const PREFIX_CHAR_CAP = 4000;
const SUFFIX_CHAR_CAP = 2000;
const PREFIX_LINE_CAP = 80;
const SUFFIX_LINE_CAP = 40;
const DEFAULT_MAX_PREDICT_MS = 800;

export function capPrefix(prefix: string): string {
  let trimmed = prefix.slice(-PREFIX_CHAR_CAP);
  const lines = trimmed.split("\n");
  if (lines.length > PREFIX_LINE_CAP) {
    trimmed = lines.slice(-PREFIX_LINE_CAP).join("\n");
  }
  return trimmed;
}

export function capSuffix(suffix: string): string {
  let trimmed = suffix.slice(0, SUFFIX_CHAR_CAP);
  const lines = trimmed.split("\n");
  if (lines.length > SUFFIX_LINE_CAP) {
    trimmed = lines.slice(0, SUFFIX_LINE_CAP).join("\n");
  }
  return trimmed;
}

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
  const prefix = capPrefix(request.prefix);
  const suffix = capSuffix(request.suffix);
  const stops = request.multiLine
    ? [...options.support.stop, "\n\n\n"]
    : [...options.support.stop, "\n"];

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
        stream: false,
        ...(options.model ? { model: options.model } : {}),
      },
      request.signal,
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
    stream: false,
    ...(options.model ? { model: options.model } : {}),
  };
  const routes: Record<FimRoute, () => Promise<string | undefined>> = {
    infill: () => tryPost(fetchImpl, `${root}/infill`,
      { ...sharedBody, input_prefix: prefix, input_suffix: suffix, prompt: "" }, request.signal, options.apiKey),
    completion: () => tryPost(fetchImpl, `${root}/completion`,
      { ...sharedBody, prompt: options.support.template(prefix, suffix) }, request.signal, options.apiKey),
    // LM Studio, oMLX and other OpenAI-style servers have no llama.cpp routes but
    // pass the FIM markers through as special tokens in a raw text completion.
    "v1-completions": () => tryPost(fetchImpl, openAiCompletionsUrl(options.endpoint ?? root), {
      prompt: options.support.template(prefix, suffix),
      max_tokens: request.maxTokens,
      temperature: 0.15,
      // oMLX before 0.8.5 ended generation at once on a bare newline stop;
      // finalise() cuts lines here instead.
      stop: options.support.stop,
      stream: false,
      ...(options.model ? { model: options.model } : {}),
    }, request.signal, options.apiKey, "openai"),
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
  body: unknown,
  signal: AbortSignal | undefined,
  apiKey: string | undefined,
  shape: "llama" | "openai" = "llama",
): Promise<string | undefined> {
  try {
    const response = await fetchImpl(url, {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        ...(apiKey ? { Authorization: `Bearer ${apiKey}` } : {}),
      },
      body: JSON.stringify(body),
      signal,
    });
    if (!response.ok) return undefined;
    const data = await response.json() as { content?: unknown; choices?: unknown };
    if (shape === "openai") {
      const first = Array.isArray(data.choices) ? data.choices[0] as { text?: unknown } : undefined;
      return typeof first?.text === "string" ? first.text : undefined;
    }
    return typeof data.content === "string" ? data.content : undefined;
  } catch {
    return undefined;
  }
}

function openAiCompletionsUrl(endpoint: string): string {
  const base = endpoint.replace(/\/+$/, "");
  return `${base.endsWith("/v1") ? base : `${base}/v1`}/completions`;
}

function finalise(content: string, suffix: string, stops: string[]): string {
  return dedupeAgainstSuffix(trimAtStops(content, stops), suffix);
}
