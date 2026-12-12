import type { ChatMessage } from "./chatClient";

const CHARS_PER_TOKEN = 4;
// Vision encoders turn a typical screenshot into roughly this many tokens.
const IMAGE_TOKENS = 1024;

export function estimateTextTokens(text: string): number {
  return Math.max(1, Math.ceil(text.length / CHARS_PER_TOKEN));
}

export function estimateChatTokens(messages: ChatMessage[]): number {
  return messages.reduce((total, message) => {
    return total + estimateTextTokens(message.role) + estimateTextTokens(message.content) + (message.images?.length ?? 0) * IMAGE_TOKENS + 4;
  }, 0);
}

export function formatTokenBudget(estimatedTokens: number, maxContextTokens: number): string {
  const percent = Math.round((estimatedTokens / maxContextTokens) * 100);
  return `~${estimatedTokens.toLocaleString()} / ${maxContextTokens.toLocaleString()} tokens (${percent}%)`;
}
