import type { SystemProbe } from "./probe";
import { MODEL_CATALOG, type ModelOption } from "./catalog";
import type { EngineWorkflow } from "./config";

export interface ModelRecommendation {
  primary: ModelOption;
  alternatives: ModelOption[];
  budgetGB: number;
  reason: string;
}

// Usable memory for model weights. Dedicated GPUs are bounded by VRAM; unified
// memory (Apple) and CPU decode leave headroom for the OS and KV cache.
export function memoryBudgetGB(probe: Pick<SystemProbe, "accelerator" | "totalRamGB" | "vramGB">): number {
  if (probe.accelerator === "cuda" || probe.accelerator === "rocm") {
    // A MoE with CPU-offload can exceed VRAM, so allow VRAM plus a slice of RAM.
    return Math.max(probe.vramGB ?? 0, Math.floor(probe.totalRamGB * 0.5));
  }
  // metal (unified) and cpu: most of RAM is usable, leave headroom for the OS + KV.
  return Math.max(2, probe.totalRamGB - 3);
}

export function recommendModel(
  probe: Pick<SystemProbe, "accelerator" | "totalRamGB" | "vramGB">,
  options: { requireMlx?: boolean; workflow?: EngineWorkflow } = {},
): ModelRecommendation {
  const budget = memoryBudgetGB(probe);
  const catalog = options.requireMlx ? MODEL_CATALOG.filter((m) => m.mlx) : MODEL_CATALOG;
  const sorted = [...catalog].sort((a, b) => a.recommendedRamGB - b.recommendedRamGB);
  const fits = sorted.filter((m) => m.recommendedRamGB <= budget);
  // Autocomplete is on by default and reuses the chat model, so the largest model
  // with infill tokens wins over a larger chat-only one (Gemma, gpt-oss).
  const fimFits = fits.filter((m) => m.fim);
  // Without agent work, a Coder model is the stronger single model: higher FIM pass
  // rate and no reasoning phase before a chat answer.
  const coderFits = options.workflow === "completion" ? fimFits.filter((m) => m.family === "qwen-coder") : [];
  const primary = coderFits.at(-1) ?? fimFits.at(-1) ?? fits.at(-1) ?? sorted[0];

  const tight = primary.recommendedRamGB > budget;
  const accel = probe.accelerator + (probe.vramGB ? `, ${probe.vramGB} GiB VRAM` : "");
  const reason = tight
    ? `~${budget} GiB usable (${accel}) is below any catalog model's recommended size; expect slow or limited output.`
    : `~${budget} GiB usable for weights (${accel}).`;

  const alternatives = sorted.filter((m) => m.alias !== primary.alias && (m.recommendedRamGB <= budget || m.recommendedRamGB <= budget + 8)).slice(-3);
  return { primary, alternatives, budgetGB: budget, reason };
}
