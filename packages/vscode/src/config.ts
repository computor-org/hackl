import * as vscode from "vscode";
import type { HacklConfig } from "./shared";
export type { HacklConfig, AutocompleteConfig } from "./shared";

export function multiLineSetting(value: unknown): "auto" | "always" | "off" {
  if (value === true) return "always";
  if (value === false) return "off";
  return value === "always" || value === "off" ? value : "auto";
}

const DEFAULTS = {
  maxToolFileChars: 12000,
  maxToolCalls: 128,
  maxContextTokens: 131072,
  enableThinking: true,
  reasoningBudget: -1,
  reasoningEffort: "medium",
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
    // API keys live in VS Code SecretStorage, never in settings.json. The
    // extension injects the key when it builds the backend; see readApiKey().
    apiKey: "",
    model: (c.get<string>("model", "") || "").trim(),
    maxToolFileChars: c.get<number>("maxToolFileChars", DEFAULTS.maxToolFileChars),
    maxToolCalls: c.get<number>("maxToolCalls", DEFAULTS.maxToolCalls),
    maxContextTokens: c.get<number>("maxContextTokens", DEFAULTS.maxContextTokens),
    maxContextTokensConfigured: hasUserConfigured(c.inspect<number>("maxContextTokens")),
    enableThinking: c.get<boolean>("enableThinking", DEFAULTS.enableThinking),
    reasoningBudget: c.get<number>("reasoningBudget", DEFAULTS.reasoningBudget),
    reasoningEffort: c.get<string>("reasoningEffort", DEFAULTS.reasoningEffort),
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
    mcp: c.get<Record<string, unknown>>("mcp", {}) ?? {},
    sandbox: readSandbox(c),
    privatePaths: stringList(c.inspect<string[]>("privatePaths")?.globalValue),
  };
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
