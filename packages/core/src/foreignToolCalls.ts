// Models trained on other agents sometimes answer in those agents' tool-call
// markup instead of HACKL_TOOL. The common forms are read as the same request
// rather than shown to the user as raw markup.

// Hermes/Qwen native, Claude-like and Qwen3-Coder XML tool calls.
const FOREIGN_MARKERS = /<tool_call>|<tool_use\b|<tool_name>|<function=[\w.-]+>/;

export function containsForeignToolCall(content: string): boolean {
  return FOREIGN_MARKERS.test(content);
}

// The call as HACKL_TOOL JSON: {"name": ..., ...arguments}.
export function foreignToolJson(content: string): string | undefined {
  const hermes = /<tool_call>\s*(\{[\s\S]*?\})\s*<\/tool_call>/.exec(content);
  if (hermes) {
    const payload = parseObject(hermes[1]);
    const name = payload?.name;
    if (typeof name !== "string") return undefined;
    const args = payload!.arguments ?? payload!.parameters ?? payload!.args;
    const parsed = typeof args === "string" ? parseObject(args) : args;
    return merged(name, parsed && typeof parsed === "object" ? parsed as Record<string, unknown> : {});
  }
  const tagged = /<tool_name>\s*([\w.-]+)\s*<\/tool_name>[\s\S]*?<(args|arguments|parameters|input)>\s*(\{[\s\S]*?\})\s*<\/\2>/.exec(content);
  if (tagged) {
    const args = parseObject(tagged[3]);
    return args ? merged(tagged[1], args) : undefined;
  }
  const xml = /<function=([\w.-]+)>([\s\S]*?)(?:<\/function>|<\/tool_call>|$)/.exec(content);
  if (xml) {
    const args: Record<string, unknown> = {};
    for (const match of xml[2].matchAll(/<parameter=([\w.-]+)>\n?([\s\S]*?)\n?<\/parameter>/g)) {
      args[match[1]] = parameterValue(match[2]);
    }
    if (Object.keys(args).length) return merged(xml[1], args);
  }
  // HACKL_TOOL JSON wrapped in someone else's markup, e.g.
  // <tool_call><function=hackl_tool>{"name": ...}</parameter></invoke>.
  const wrapped = firstJsonObject(content);
  return typeof wrapped?.name === "string" ? JSON.stringify(wrapped) : undefined;
}

function firstJsonObject(content: string): Record<string, unknown> | undefined {
  for (let start = content.indexOf("{"); start >= 0; start = content.indexOf("{", start + 1)) {
    const end = balancedEnd(content, start);
    if (end < 0) return undefined;
    const value = parseObject(content.slice(start, end + 1));
    if (value) return value;
  }
  return undefined;
}

function balancedEnd(text: string, start: number): number {
  let depth = 0;
  let inString = false;
  for (let index = start; index < text.length; index++) {
    const char = text[index];
    if (inString) {
      if (char === "\\") index++;
      else if (char === "\"") inString = false;
    } else if (char === "\"") inString = true;
    else if (char === "{") depth++;
    else if (char === "}" && --depth === 0) return index;
  }
  return -1;
}

function merged(name: string, args: Record<string, unknown>): string {
  return JSON.stringify({ ...args, name });
}

function parseObject(text: string): Record<string, unknown> | undefined {
  try {
    const value: unknown = JSON.parse(text);
    return value && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
  } catch {
    return undefined;
  }
}

// Qwen3-Coder writes arrays and numbers as JSON and text as is.
function parameterValue(raw: string): unknown {
  const text = raw.trim();
  if (/^[[{\d-]/.test(text) || text === "true" || text === "false") {
    try { return JSON.parse(text); } catch { /* plain text */ }
  }
  return raw;
}
