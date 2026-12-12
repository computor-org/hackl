import { spawn } from "node:child_process";
import * as fsp from "node:fs/promises";
import * as path from "node:path";
import type { ToolResult } from "./tools";

// read_file on images and PDFs. An image goes to the model as an image, which
// a multimodal model (Qwen4 with its projector) can look at. A PDF becomes
// text through poppler's pdftotext when it is installed; otherwise the model
// is pointed at a PDF tool from an MCP server.

const IMAGE_TYPES: Record<string, string> = {
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".bmp": "image/bmp",
};
const MAX_IMAGE_BYTES = 8_000_000;
const PDF_PAGES = 20;
const PDF_TIMEOUT_MS = 30_000;

export function imageMimeType(file: string): string | undefined {
  return IMAGE_TYPES[path.extname(file).toLowerCase()];
}

export async function imageDataUrl(file: string): Promise<string | undefined> {
  const mime = imageMimeType(file);
  if (!mime) return undefined;
  const stat = await fsp.stat(file);
  if (stat.size > MAX_IMAGE_BYTES) return undefined;
  return `data:${mime};base64,${(await fsp.readFile(file)).toString("base64")}`;
}

// undefined: not a media file, read it as text.
export async function readMediaFile(file: string, shown: string, pages: { start?: number; end?: number }, maxChars: number): Promise<ToolResult | undefined> {
  if (imageMimeType(file)) {
    const url = await imageDataUrl(file);
    if (!url) return { ok: false, content: `${shown} is larger than ${MAX_IMAGE_BYTES / 1_000_000} MB.` };
    return { ok: true, content: `Image ${shown} is attached to this message.`, images: [url] };
  }
  if (path.extname(file).toLowerCase() === ".pdf") return readPdf(file, shown, pages, maxChars);
  return undefined;
}

async function readPdf(file: string, shown: string, pages: { start?: number; end?: number }, maxChars: number): Promise<ToolResult> {
  const first = Math.max(1, pages.start ?? 1);
  const last = Math.max(first, pages.end ?? first + PDF_PAGES - 1);
  const result = await run("pdftotext", ["-layout", "-f", String(first), "-l", String(last), file, "-"]);
  if (result.missing) {
    return { ok: false, content: `${shown} is a PDF. Reading it needs poppler's pdftotext, which is not installed. Use a PDF tool from an MCP server if one is listed.` };
  }
  if (result.code !== 0) return { ok: false, content: `pdftotext could not read ${shown}: ${result.err.trim().split("\n")[0]}` };
  const text = result.out.replace(/\f/g, "\n[page break]\n").trim();
  const cut = text.length > maxChars ? `${text.slice(0, maxChars)}\n[cut at ${maxChars} characters; read fewer pages with start_line/end_line as page numbers]` : text;
  return { ok: true, content: `PDF ${shown}, pages ${first}-${last} (start_line/end_line select pages):\n${cut || "[no text layer: a scanned PDF]"}` };
}

function run(command: string, args: string[]): Promise<{ code: number; out: string; err: string; missing?: boolean }> {
  return new Promise((resolve) => {
    const child = spawn(command, args);
    let out = "";
    let err = "";
    const timer = setTimeout(() => child.kill(), PDF_TIMEOUT_MS);
    child.stdout.on("data", (chunk) => { out += chunk; });
    child.stderr.on("data", (chunk) => { err += chunk; });
    child.on("error", (error: NodeJS.ErrnoException) => { clearTimeout(timer); resolve({ code: -1, out, err: error.message, missing: error.code === "ENOENT" }); });
    child.on("close", (code) => { clearTimeout(timer); resolve({ code: code ?? -1, out, err }); });
  });
}

// Whether the server's model takes images: llama.cpp reports it in /props,
// several servers list "vision" or "multimodal" among a model's capabilities.
// undefined when the server says neither.
export async function detectVision(endpoint: string, model: string | undefined, fetchImpl: typeof fetch = fetch): Promise<boolean | undefined> {
  const base = endpoint.replace(/\/+$/, "").replace(/\/v1$/, "");
  const props = await getJson(fetchImpl, `${base}/props`) as { modalities?: { vision?: unknown } } | undefined;
  if (typeof props?.modalities?.vision === "boolean") return props.modalities.vision;
  const listing = await getJson(fetchImpl, `${base}/v1/models`) as { data?: unknown[]; models?: unknown[] } | undefined;
  const entries = [...(listing?.data ?? []), ...(listing?.models ?? [])] as { id?: string; name?: string; model?: string; capabilities?: unknown }[];
  const entry = entries.find((item) => !model || [item.id, item.name, item.model].includes(model)) ?? entries[0];
  if (!Array.isArray(entry?.capabilities)) return undefined;
  return entry.capabilities.some((capability) => capability === "vision" || capability === "multimodal");
}

async function getJson(fetchImpl: typeof fetch, url: string): Promise<unknown> {
  try {
    const response = await fetchImpl(url, { signal: AbortSignal.timeout(3000) });
    return response.ok ? await response.json() : undefined;
  } catch {
    return undefined;
  }
}
