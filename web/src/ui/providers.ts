export type ProviderId = "codex" | "claude" | "antigravity";

/** The name of each provider, and of the site where people sign in to it. */
export const providers: Record<ProviderId, { name: string; site: string }> = {
  claude: { name: "Claude", site: "Anthropic" },
  codex: { name: "ChatGPT", site: "OpenAI" },
  antigravity: { name: "Antigravity", site: "Google" },
};

// Providers return a mix of plan IDs and display names.
export function planName(value: string) {
  if (/^pro[-_]?lite$/i.test(value)) return "Pro Lite";
  if (!/^[a-z0-9_-]+$/.test(value)) return value;
  return value
    .replace(/[-_]+/g, " ")
    .replace(/\b[a-z]/g, (c) => c.toUpperCase());
}

// Claude can label a concrete model "Default (recommended)" or omit its
// version. Name the actual grant here, keeping the original ID for requests.
export function modelName({ id, name }: { id: string; name: string }) {
  const claude = /^claude-([a-z]+)-(\d+)-(\d+)$/.exec(id);
  if (claude) {
    const [, family, major, minor] = claude;
    return `Claude ${family![0]!.toUpperCase() + family.slice(1)} ${major}.${minor}`;
  }
  if (!name || /^default\b/i.test(name)) return id;
  return name.replace(/^(GPT-\d+(?:\.\d+)?)-(?=[A-Z])/, "$1 ");
}

export const effortNames: Record<string, string> = {
  low: "Low",
  medium: "Medium",
  high: "High",
  xhigh: "Extra high",
  max: "Max",
  persistent: "Persistent",
};

/** How screens call one of several accounts. */
export function accountLabel({ provider, name }: { provider: ProviderId; name: string }) {
  const brand = providers[provider].name;
  return name === brand ? brand : brand + " · " + name;
}
