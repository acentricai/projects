/** Reads a number of tokens as someone types it. Zero means the provider's default, undefined is a mistake. */
export function readTokens(text: string, provider: string) {
  const digits = text.trim();
  const tokens = Number(digits);
  if (!/^\d*$/.test(digits) || !Number.isSafeInteger(tokens)) return;
  if (provider === "claude" && tokens > 0 && tokens < 100_000) return;
  return tokens;
}
