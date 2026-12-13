import * as vscode from "vscode";
import type { HacklConfig } from "./shared";
export type { HacklConfig, AutocompleteConfig } from "./shared";

function multiLineSetting(value: unknown): "auto" | "always" | "off" {
  if (value === true) return "always";
  if (value === false) return "off";
  return value === "always" || value === "off" ? value : "auto";
}

const DEFAULTS = {
  maxToolFileChars: 12000,
  enableThinking: true,
  debug: false,
  persistSessions: true,
  codexEnabled: true,
  codexCommand: "codex",
  codexModel: "",
  autocompleteEnabled: true,
  autocompleteMaxTokens: 128,
  autocompleteDebounceMs: 120,
  autocompleteMaxPredictMs: 1000,
  autocompleteContextFiles: 3,
  autocompleteDisabledLanguages: ["plaintext", "markdown", "scminput"],
};

interface Inspect<T> {
  globalValue?: T;
  workspaceValue?: T;
  workspaceFolderValue?: T;
  globalLanguageValue?: T;
  workspaceLanguageValue?: T;
  workspaceFolderLanguageValue?: T;
}

export function hasUserConfigured<T>(inspection: Inspect<T> | undefined): boolean {
  if (!inspection) return false;
  return [
    inspection.globalValue,
    inspection.workspaceValue,
    inspection.workspaceFolderValue,
    inspection.globalLanguageValue,
    inspection.workspaceLanguageValue,
    inspection.workspaceFolderLanguageValue,
  ].some((value) => value !== undefined && (typeof value !== "string" || value.trim() !== ""));
}

export function readHacklConfig(): HacklConfig {
  const c = vscode.workspace.getConfiguration("hackl");
  return {
    endpoint: (c.get<string>("endpoint", "") || "").trim(),
    endpointConfigured: hasUserConfigured(c.inspect<string>("endpoint")),
    model: (c.get<string>("model", "") || "").trim(),
    maxToolFileChars: c.get<number>("maxToolFileChars", DEFAULTS.maxToolFileChars),
    enableThinking: c.get<boolean>("enableThinking", DEFAULTS.enableThinking),
    debug: c.get<boolean>("debug", DEFAULTS.debug),
    persistSessions: c.get<boolean>("persistSessions", DEFAULTS.persistSessions),
    codexEnabled: c.get<boolean>("codex.enabled", DEFAULTS.codexEnabled),
    codexCommand: (c.get<string>("codex.command", DEFAULTS.codexCommand) || DEFAULTS.codexCommand).trim(),
    codexModel: (c.get<string>("codex.model", DEFAULTS.codexModel) || "").trim(),
    autocomplete: {
      enabled: c.get<boolean>("autocomplete.enabled", DEFAULTS.autocompleteEnabled),
      endpoint: (c.get<string>("autocomplete.endpoint", "") || "").trim(),
      endpointConfigured: hasUserConfigured(c.inspect<string>("autocomplete.endpoint")),
      model: (c.get<string>("autocomplete.model", "") || "").trim(),
      maxTokens: c.get<number>("autocomplete.maxTokens", DEFAULTS.autocompleteMaxTokens),
      debounceMs: c.get<number>("autocomplete.debounceMs", DEFAULTS.autocompleteDebounceMs),
      // Earlier versions took a boolean here.
      multiLine: multiLineSetting(c.get<unknown>("autocomplete.multiLine", "auto")),
      maxPredictMs: c.get<number>("autocomplete.maxPredictMs", DEFAULTS.autocompleteMaxPredictMs),
      contextFiles: Math.max(0, Math.min(10, c.get<number>("autocomplete.contextFiles", DEFAULTS.autocompleteContextFiles))),
      disabledLanguages: stringList(c.get<unknown>("autocomplete.disabledLanguages", DEFAULTS.autocompleteDisabledLanguages)),
    },
  };
}

// Settings the binary takes from this editor instead of ~/.config/hackl.
// Only values the user set go: a default sent along would override the
// config file.
const AGENT_SETTINGS: Record<string, string> = {
  endpoint: "endpoint",
  model: "model",
  maxToolFileChars: "maxToolFileChars",
  maxToolCalls: "maxToolCalls",
  maxContextTokens: "maxContextTokens",
  enableThinking: "enableThinking",
  reasoningBudget: "reasoningBudget",
  reasoningEffort: "reasoningEffort",
  codexCommand: "codex.command",
};

export function agentSettings(c: vscode.WorkspaceConfiguration): Record<string, unknown> {
  const settings: Record<string, unknown> = {};
  for (const [key, setting] of Object.entries(AGENT_SETTINGS)) {
    if (!hasUserConfigured(c.inspect(setting))) continue;
    const value = c.get<unknown>(setting);
    settings[key] = typeof value === "string" ? value.trim() : value;
  }
  const sandbox = readSandbox(c);
  if (Object.keys(sandbox).length) settings.sandbox = sandbox;
  const mcp = c.get<Record<string, unknown>>("mcp", {}) ?? {};
  if (Object.keys(mcp).length) settings.mcp = mcp;
  const privatePaths = stringList(c.inspect<string[]>("privatePaths")?.globalValue);
  if (privatePaths.length) settings.privatePaths = privatePaths;
  return settings;
}

// Only the user's own settings count: an opened folder must not switch its own
// sandbox off through .vscode/settings.json.
function readSandbox(c: vscode.WorkspaceConfiguration): Record<string, unknown> {
  const user = <T>(key: string): T | undefined => c.inspect<T>(key)?.globalValue;
  const values: Record<string, unknown> = {
    mode: user<string>("sandbox.mode"),
    network: user<boolean>("sandbox.network"),
    wrapper: user<string[]>("sandbox.wrapper"),
    writable: user<string[]>("sandbox.writable"),
  };
  return Object.fromEntries(Object.entries(values).filter(([, value]) => value !== undefined));
}

function stringList(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];
}
